// kaxcam-vcam.dll — 64-bit Windows DirectShow Virtual Camera Filter.
// Reads planar I420 frames from Named Shared Memory ("Local\KaxcamSharedFrame") written by
// kaxcam.exe using a lock-free odd/even seqlock, and exposes "kaxcam" under
// CLSID_VideoInputDeviceCategory in NV12 and YUY2 formats (1080p/720p @ 30/60 fps).

#define NOMINMAX
#include <windows.h>
#include <dshow.h>
#include <dvdmedia.h>
#include <olectl.h>
#include <initguid.h>
#include <intrin.h>

#include <atomic>
#include <cstdint>
#include <cstring>
#include <cwchar>
#include <new>
#include <vector>

#pragma comment(lib, "strmiids.lib")
#pragma comment(lib, "ole32.lib")
#pragma comment(lib, "oleaut32.lib")
#pragma comment(lib, "advapi32.lib")
#pragma comment(lib, "uuid.lib")
#pragma comment(lib, "winmm.lib")

// {D4A8C7E1-6B92-4F15-9A3D-8E2F1B5C09A4}
DEFINE_GUID(CLSID_KaxcamVirtualCamera,
    0xd4a8c7e1, 0x6b92, 0x4f15, 0x9a, 0x3d, 0x8e, 0x2f, 0x1b, 0x5c, 0x09, 0xa4);

namespace {

constexpr wchar_t kFilterName[]   = L"kaxcam";
constexpr wchar_t kClsidStr[]     = L"{D4A8C7E1-6B92-4F15-9A3D-8E2F1B5C09A4}";
constexpr wchar_t kShmName[]      = L"Local\\KaxcamSharedFrame";
constexpr uint32_t kShmMagic      = 0x4D43584Bu; // "KXCM"
constexpr uint32_t kShmVersion    = 1u;
constexpr uint32_t kShmMaxW       = 3840u;
constexpr uint32_t kShmMaxH       = 2160u;
constexpr size_t   kShmHeaderSize = 64u;
constexpr size_t   kShmTotalBytes = kShmHeaderSize + (size_t(kShmMaxW) * size_t(kShmMaxH) * 3u) / 2u;
constexpr int64_t  kStaleLimitMs  = 2000;

#pragma pack(push, 1)
struct KaxcamShmHeader {
    uint32_t magic;
    uint32_t version;
    volatile LONG64 seq;
    uint32_t width;
    uint32_t height;
    uint32_t fps;
    uint32_t reserved;
    volatile LONG64 timestampUnixMs;
    uint8_t  pad[24];
};
#pragma pack(pop)
static_assert(sizeof(KaxcamShmHeader) == kShmHeaderSize, "KaxcamShmHeader must be 64 bytes");

HMODULE g_hModule = nullptr;
volatile LONG g_dllRefCount = 0;

void DllAddRef()  { InterlockedIncrement(&g_dllRefCount); }
void DllRelease() { InterlockedDecrement(&g_dllRefCount); }

int64_t CurrentUnixMs() {
    FILETIME ft{};
    GetSystemTimeAsFileTime(&ft);
    ULARGE_INTEGER uli{};
    uli.LowPart  = ft.dwLowDateTime;
    uli.HighPart = ft.dwHighDateTime;
    // Windows epoch (1601-01-01) to Unix epoch (1970-01-01) in 100ns ticks.
    constexpr uint64_t kEpochDiff100ns = 116444736000000000ULL;
    if (uli.QuadPart < kEpochDiff100ns) {
        return 0;
    }
    return static_cast<int64_t>((uli.QuadPart - kEpochDiff100ns) / 10000ULL);
}

struct FormatSpec {
    int width;
    int height;
    int fps;
    bool isNV12; // true = NV12 (12 bpp), false = YUY2 (16 bpp)
};

constexpr FormatSpec kFormats[] = {
    {1920, 1080, 30, true},
    {1920, 1080, 30, false},
    {1920, 1080, 60, true},
    {1920, 1080, 60, false},
    {1280,  720, 30, true},
    {1280,  720, 30, false},
    {1280,  720, 60, true},
    {1280,  720, 60, false},
};
constexpr int kFormatCount = static_cast<int>(sizeof(kFormats) / sizeof(kFormats[0]));

ULONG SampleBytesFor(int w, int h, bool isNV12) {
    return isNV12 ? static_cast<ULONG>((w * h * 3) / 2) : static_cast<ULONG>(w * h * 2);
}

void FreeMediaTypeFields(AM_MEDIA_TYPE& mt) {
    if (mt.cbFormat != 0 && mt.pbFormat != nullptr) {
        CoTaskMemFree(mt.pbFormat);
        mt.cbFormat = 0;
        mt.pbFormat = nullptr;
    }
    if (mt.pUnk != nullptr) {
        mt.pUnk->Release();
        mt.pUnk = nullptr;
    }
}

void DeleteMediaTypePtr(AM_MEDIA_TYPE* pmt) {
    if (pmt != nullptr) {
        FreeMediaTypeFields(*pmt);
        CoTaskMemFree(pmt);
    }
}

HRESULT CopyMediaTypeFields(AM_MEDIA_TYPE* dst, const AM_MEDIA_TYPE* src) {
    if (!dst || !src) return E_POINTER;
    *dst = *src;
    dst->pUnk = nullptr;
    dst->pbFormat = nullptr;
    dst->cbFormat = 0;
    if (src->cbFormat > 0 && src->pbFormat != nullptr) {
        dst->pbFormat = static_cast<BYTE*>(CoTaskMemAlloc(src->cbFormat));
        if (!dst->pbFormat) return E_OUTOFMEMORY;
        std::memcpy(dst->pbFormat, src->pbFormat, src->cbFormat);
        dst->cbFormat = src->cbFormat;
    }
    if (src->pUnk != nullptr) {
        dst->pUnk = src->pUnk;
        dst->pUnk->AddRef();
    }
    return S_OK;
}

HRESULT FillFormatMediaType(const FormatSpec& spec, AM_MEDIA_TYPE* pmt) {
    if (!pmt) return E_POINTER;
    std::memset(pmt, 0, sizeof(AM_MEDIA_TYPE));

    auto* vih = static_cast<VIDEOINFOHEADER*>(CoTaskMemAlloc(sizeof(VIDEOINFOHEADER)));
    if (!vih) return E_OUTOFMEMORY;
    std::memset(vih, 0, sizeof(VIDEOINFOHEADER));

    const ULONG frameBytes = SampleBytesFor(spec.width, spec.height, spec.isNV12);
    const REFERENCE_TIME interval = 10000000LL / spec.fps;

    vih->AvgTimePerFrame       = interval;
    vih->dwBitRate             = frameBytes * 8u * static_cast<ULONG>(spec.fps);
    vih->bmiHeader.biSize      = sizeof(BITMAPINFOHEADER);
    vih->bmiHeader.biWidth     = spec.width;
    vih->bmiHeader.biHeight    = spec.height; // positive = standard top-down for YUV FOURCCs
    vih->bmiHeader.biPlanes    = 1;
    vih->bmiHeader.biBitCount  = spec.isNV12 ? 12 : 16;
    vih->bmiHeader.biCompression = spec.isNV12 ? MAKEFOURCC('N', 'V', '1', '2') : MAKEFOURCC('Y', 'U', 'Y', '2');
    vih->bmiHeader.biSizeImage = frameBytes;

    pmt->majortype            = MEDIATYPE_Video;
    pmt->subtype              = spec.isNV12 ? MEDIASUBTYPE_NV12 : MEDIASUBTYPE_YUY2;
    pmt->bFixedSizeSamples    = TRUE;
    pmt->bTemporalCompression = FALSE;
    pmt->lSampleSize          = frameBytes;
    pmt->formattype           = FORMAT_VideoInfo;
    pmt->cbFormat             = sizeof(VIDEOINFOHEADER);
    pmt->pbFormat             = reinterpret_cast<BYTE*>(vih);
    return S_OK;
}

bool ExtractSpecFromMediaType(const AM_MEDIA_TYPE* pmt, FormatSpec* out) {
    if (!pmt || !out) return false;
    if (pmt->majortype != MEDIATYPE_Video) return false;
    bool isNV12 = false;
    if (pmt->subtype == MEDIASUBTYPE_NV12) {
        isNV12 = true;
    } else if (pmt->subtype == MEDIASUBTYPE_YUY2) {
        isNV12 = false;
    } else {
        return false;
    }
    if (pmt->formattype != FORMAT_VideoInfo || pmt->cbFormat < sizeof(VIDEOINFOHEADER) || !pmt->pbFormat) {
        return false;
    }
    const auto* vih = reinterpret_cast<const VIDEOINFOHEADER*>(pmt->pbFormat);
    const int w = vih->bmiHeader.biWidth;
    const int h = vih->bmiHeader.biHeight < 0 ? -vih->bmiHeader.biHeight : vih->bmiHeader.biHeight;
    if (!((w == 1920 && h == 1080) || (w == 1280 && h == 720))) {
        return false;
    }
    int fps = 30;
    if (vih->AvgTimePerFrame > 0) {
        fps = static_cast<int>((10000000LL + vih->AvgTimePerFrame / 2) / vih->AvgTimePerFrame);
        if (fps < 15) fps = 15;
        if (fps > 60) fps = 60;
    }
    *out = FormatSpec{w, h, fps, isNV12};
    return true;
}

void WriteStandbyFrame(uint8_t* dst, int dstW, int dstH, bool isNV12, uint64_t tick) {
    // Clean dark Rec.709 neutral studio slate (Y=22, U=128, V=128) with subtle breathing indicator bar.
    const uint8_t pulseY = static_cast<uint8_t>(42 + ((tick % 60) < 30 ? (tick % 30) : (60 - (tick % 60))));
    const int barW = dstW / 6;
    const int barH = 6;
    const int barX0 = (dstW - barW) / 2;
    const int barY0 = dstH / 2 - barH / 2;

    if (isNV12) {
        std::memset(dst, 22, static_cast<size_t>(dstW) * static_cast<size_t>(dstH));
        for (int y = barY0; y < barY0 + barH && y < dstH; ++y) {
            if (y >= 0) {
                std::memset(dst + static_cast<size_t>(y) * dstW + barX0, pulseY, barW);
            }
        }
        std::memset(dst + static_cast<size_t>(dstW) * dstH, 128, (static_cast<size_t>(dstW) * dstH) / 2);
    } else {
        for (int y = 0; y < dstH; ++y) {
            uint8_t* row = dst + static_cast<size_t>(y) * dstW * 2;
            const bool inBarY = (y >= barY0 && y < barY0 + barH);
            for (int x = 0; x < dstW; x += 2) {
                const uint8_t yv = (inBarY && x >= barX0 && x < barX0 + barW) ? pulseY : 22;
                row[x * 2 + 0] = yv;
                row[x * 2 + 1] = 128;
                row[x * 2 + 2] = yv;
                row[x * 2 + 3] = 128;
            }
        }
    }
}

void ConvertI420ToOutput(
    const uint8_t* srcI420, int srcW, int srcH,
    uint8_t* dst, int dstW, int dstH, bool isNV12) {

    const uint8_t* srcY = srcI420;
    const uint8_t* srcU = srcY + static_cast<size_t>(srcW) * srcH;
    const uint8_t* srcV = srcU + (static_cast<size_t>(srcW) / 2) * (srcH / 2);

    if (isNV12) {
        uint8_t* dstY  = dst;
        uint8_t* dstUV = dst + static_cast<size_t>(dstW) * dstH;
        if (srcW == dstW && srcH == dstH) {
            std::memcpy(dstY, srcY, static_cast<size_t>(dstW) * dstH);
            const size_t uvCount = (static_cast<size_t>(dstW) / 2) * (dstH / 2);
            for (size_t i = 0; i < uvCount; ++i) {
                dstUV[i * 2 + 0] = srcU[i];
                dstUV[i * 2 + 1] = srcV[i];
            }
            return;
        }
        for (int y = 0; y < dstH; ++y) {
            const int sy = (y * srcH) / dstH;
            const uint8_t* sRow = srcY + static_cast<size_t>(sy) * srcW;
            uint8_t* dRow = dstY + static_cast<size_t>(y) * dstW;
            for (int x = 0; x < dstW; ++x) {
                dRow[x] = sRow[(x * srcW) / dstW];
            }
        }
        const int dstCW = dstW / 2;
        const int dstCH = dstH / 2;
        const int srcCW = srcW / 2;
        const int srcCH = srcH / 2;
        for (int cy = 0; cy < dstCH; ++cy) {
            const int scy = (cy * srcCH) / dstCH;
            const uint8_t* uRow = srcU + static_cast<size_t>(scy) * srcCW;
            const uint8_t* vRow = srcV + static_cast<size_t>(scy) * srcCW;
            uint8_t* uvRow = dstUV + static_cast<size_t>(cy) * dstW;
            for (int cx = 0; cx < dstCW; ++cx) {
                const int scx = (cx * srcCW) / dstCW;
                uvRow[cx * 2 + 0] = uRow[scx];
                uvRow[cx * 2 + 1] = vRow[scx];
            }
        }
    } else {
        const int srcCW = srcW / 2;
        const int srcCH = srcH / 2;
        for (int y = 0; y < dstH; ++y) {
            const int sy  = (y * srcH) / dstH;
            const int scy = ((y / 2) * srcCH) / (dstH / 2);
            const uint8_t* yRow = srcY + static_cast<size_t>(sy) * srcW;
            const uint8_t* uRow = srcU + static_cast<size_t>(scy) * srcCW;
            const uint8_t* vRow = srcV + static_cast<size_t>(scy) * srcCW;
            uint8_t* dRow = dst + static_cast<size_t>(y) * dstW * 2;
            for (int x = 0; x < dstW; x += 2) {
                const int sx0 = (x * srcW) / dstW;
                const int sx1 = ((x + 1) * srcW) / dstW;
                const int scx = ((x / 2) * srcCW) / (dstW / 2);
                dRow[x * 2 + 0] = yRow[sx0];
                dRow[x * 2 + 1] = uRow[scx];
                dRow[x * 2 + 2] = yRow[sx1];
                dRow[x * 2 + 3] = vRow[scx];
            }
        }
    }
}

class KaxcamFilter;
class KaxcamPin;

class MediaTypeEnum final : public IEnumMediaTypes {
public:
    explicit MediaTypeEnum(ULONG index = 0) : m_ref(1), m_index(index) { DllAddRef(); }
    ~MediaTypeEnum() { DllRelease(); }

    STDMETHODIMP QueryInterface(REFIID riid, void** ppv) override {
        if (!ppv) return E_POINTER;
        if (riid == IID_IUnknown || riid == IID_IEnumMediaTypes) {
            *ppv = static_cast<IEnumMediaTypes*>(this);
            AddRef();
            return S_OK;
        }
        *ppv = nullptr;
        return E_NOINTERFACE;
    }
    STDMETHODIMP_(ULONG) AddRef() override { return InterlockedIncrement(&m_ref); }
    STDMETHODIMP_(ULONG) Release() override {
        ULONG r = InterlockedDecrement(&m_ref);
        if (r == 0) delete this;
        return r;
    }

    STDMETHODIMP Next(ULONG cMediaTypes, AM_MEDIA_TYPE** ppMediaTypes, ULONG* pcFetched) override {
        if (!ppMediaTypes) return E_POINTER;
        if (cMediaTypes != 1 && !pcFetched) return E_INVALIDARG;
        ULONG fetched = 0;
        while (fetched < cMediaTypes && m_index < static_cast<ULONG>(kFormatCount)) {
            auto* pmt = static_cast<AM_MEDIA_TYPE*>(CoTaskMemAlloc(sizeof(AM_MEDIA_TYPE)));
            if (!pmt) break;
            if (FAILED(FillFormatMediaType(kFormats[m_index], pmt))) {
                CoTaskMemFree(pmt);
                break;
            }
            ppMediaTypes[fetched++] = pmt;
            ++m_index;
        }
        if (pcFetched) *pcFetched = fetched;
        return (fetched == cMediaTypes) ? S_OK : S_FALSE;
    }
    STDMETHODIMP Skip(ULONG cMediaTypes) override {
        m_index += cMediaTypes;
        return (m_index <= static_cast<ULONG>(kFormatCount)) ? S_OK : S_FALSE;
    }
    STDMETHODIMP Reset() override {
        m_index = 0;
        return S_OK;
    }
    STDMETHODIMP Clone(IEnumMediaTypes** ppEnum) override {
        if (!ppEnum) return E_POINTER;
        *ppEnum = new (std::nothrow) MediaTypeEnum(m_index);
        return *ppEnum ? S_OK : E_OUTOFMEMORY;
    }

private:
    volatile LONG m_ref;
    ULONG m_index;
};

class PinEnum final : public IEnumPins {
public:
    PinEnum(IPin* pin, ULONG index = 0) : m_ref(1), m_pin(pin), m_index(index) {
        DllAddRef();
        if (m_pin) m_pin->AddRef();
    }
    ~PinEnum() {
        if (m_pin) m_pin->Release();
        DllRelease();
    }

    STDMETHODIMP QueryInterface(REFIID riid, void** ppv) override {
        if (!ppv) return E_POINTER;
        if (riid == IID_IUnknown || riid == IID_IEnumPins) {
            *ppv = static_cast<IEnumPins*>(this);
            AddRef();
            return S_OK;
        }
        *ppv = nullptr;
        return E_NOINTERFACE;
    }
    STDMETHODIMP_(ULONG) AddRef() override { return InterlockedIncrement(&m_ref); }
    STDMETHODIMP_(ULONG) Release() override {
        ULONG r = InterlockedDecrement(&m_ref);
        if (r == 0) delete this;
        return r;
    }

    STDMETHODIMP Next(ULONG cPins, IPin** ppPins, ULONG* pcFetched) override {
        if (!ppPins) return E_POINTER;
        if (cPins != 1 && !pcFetched) return E_INVALIDARG;
        ULONG fetched = 0;
        if (cPins > 0 && m_index == 0 && m_pin != nullptr) {
            ppPins[0] = m_pin;
            m_pin->AddRef();
            fetched = 1;
            m_index = 1;
        }
        if (pcFetched) *pcFetched = fetched;
        return (fetched == cPins) ? S_OK : S_FALSE;
    }
    STDMETHODIMP Skip(ULONG cPins) override {
        m_index += cPins;
        return (m_index <= 1) ? S_OK : S_FALSE;
    }
    STDMETHODIMP Reset() override {
        m_index = 0;
        return S_OK;
    }
    STDMETHODIMP Clone(IEnumPins** ppEnum) override {
        if (!ppEnum) return E_POINTER;
        *ppEnum = new (std::nothrow) PinEnum(m_pin, m_index);
        return *ppEnum ? S_OK : E_OUTOFMEMORY;
    }

private:
    volatile LONG m_ref;
    IPin* m_pin;
    ULONG m_index;
};

class KaxcamPin final :
    public IPin,
    public IAMStreamConfig,
    public IKsPropertySet,
    public IQualityControl {
public:
    explicit KaxcamPin(KaxcamFilter* parent);
    ~KaxcamPin();

    // IUnknown (delegates lifetime to parent filter, standard DirectShow pin aggregation)
    STDMETHODIMP QueryInterface(REFIID riid, void** ppv) override;
    STDMETHODIMP_(ULONG) AddRef() override;
    STDMETHODIMP_(ULONG) Release() override;

    // IPin
    STDMETHODIMP Connect(IPin* pReceivePin, const AM_MEDIA_TYPE* pmt) override;
    STDMETHODIMP ReceiveConnection(IPin* pConnector, const AM_MEDIA_TYPE* pmt) override;
    STDMETHODIMP Disconnect() override;
    STDMETHODIMP ConnectedTo(IPin** pPin) override;
    STDMETHODIMP ConnectionMediaType(AM_MEDIA_TYPE* pmt) override;
    STDMETHODIMP QueryPinInfo(PIN_INFO* pInfo) override;
    STDMETHODIMP QueryDirection(PIN_DIRECTION* pPinDir) override;
    STDMETHODIMP QueryId(LPWSTR* Id) override;
    STDMETHODIMP QueryAccept(const AM_MEDIA_TYPE* pmt) override;
    STDMETHODIMP EnumMediaTypes(IEnumMediaTypes** ppEnum) override;
    STDMETHODIMP QueryInternalConnections(IPin** apPin, ULONG* nPin) override;
    STDMETHODIMP EndOfStream() override { return S_OK; }
    STDMETHODIMP BeginFlush() override { return E_UNEXPECTED; }
    STDMETHODIMP EndFlush() override { return E_UNEXPECTED; }
    STDMETHODIMP NewSegment(REFERENCE_TIME, REFERENCE_TIME, double) override { return S_OK; }

    // IAMStreamConfig
    STDMETHODIMP SetFormat(AM_MEDIA_TYPE* pmt) override;
    STDMETHODIMP GetFormat(AM_MEDIA_TYPE** ppmt) override;
    STDMETHODIMP GetNumberOfCapabilities(int* piCount, int* piSize) override;
    STDMETHODIMP GetStreamCaps(int iIndex, AM_MEDIA_TYPE** ppmt, BYTE* pSCC) override;

    // IKsPropertySet
    STDMETHODIMP Set(REFGUID, DWORD, LPVOID, DWORD, LPVOID, DWORD) override { return E_NOTIMPL; }
    STDMETHODIMP Get(REFGUID guidPropSet, DWORD dwPropID, LPVOID, DWORD, LPVOID pPropData, DWORD cbPropData, DWORD* pcbReturned) override;
    STDMETHODIMP QuerySupported(REFGUID guidPropSet, DWORD dwPropID, DWORD* pTypeSupport) override;

    // IQualityControl
    STDMETHODIMP Notify(IBaseFilter*, Quality) override { return S_OK; }
    STDMETHODIMP SetSink(IQualityControl*) override { return S_OK; }

    HRESULT StartStreaming();
    void StopStreaming();

private:
    static DWORD WINAPI ThreadEntry(LPVOID param);
    void PushLoop();
    bool TryReadShmToOutput(uint8_t* dst, const FormatSpec& spec);
    void CloseShm();

    KaxcamFilter* m_filter;
    FormatSpec    m_spec;
    AM_MEDIA_TYPE m_mt;

    IPin*          m_connectedPin = nullptr;
    IMemInputPin*  m_memInput     = nullptr;
    IMemAllocator* m_allocator    = nullptr;

    HANDLE  m_stopEvent = nullptr;
    HANDLE  m_thread    = nullptr;

    HANDLE  m_shmHandle = nullptr;
    const uint8_t* m_shmView = nullptr;
    std::vector<uint8_t> m_scratchI420;
};

class KaxcamFilter final :
    public IBaseFilter,
    public IAMFilterMiscFlags {
public:
    KaxcamFilter() : m_ref(1), m_state(State_Stopped), m_clock(nullptr), m_graph(nullptr), m_pin(nullptr) {
        DllAddRef();
        InitializeCriticalSection(&m_cs);
        m_pin = new (std::nothrow) KaxcamPin(this);
    }

    ~KaxcamFilter() {
        if (m_pin) {
            m_pin->StopStreaming();
            delete m_pin;
            m_pin = nullptr;
        }
        if (m_clock) {
            m_clock->Release();
            m_clock = nullptr;
        }
        DeleteCriticalSection(&m_cs);
        DllRelease();
    }

    CRITICAL_SECTION* LockPtr() { return &m_cs; }
    FILTER_STATE CurrentState() const { return m_state.load(std::memory_order_acquire); }

    // IUnknown
    STDMETHODIMP QueryInterface(REFIID riid, void** ppv) override {
        if (!ppv) return E_POINTER;
        if (riid == IID_IUnknown || riid == IID_IPersist || riid == IID_IMediaFilter || riid == IID_IBaseFilter) {
            *ppv = static_cast<IBaseFilter*>(this);
            AddRef();
            return S_OK;
        }
        if (riid == IID_IAMFilterMiscFlags) {
            *ppv = static_cast<IAMFilterMiscFlags*>(this);
            AddRef();
            return S_OK;
        }
        *ppv = nullptr;
        return E_NOINTERFACE;
    }
    STDMETHODIMP_(ULONG) AddRef() override { return InterlockedIncrement(&m_ref); }
    STDMETHODIMP_(ULONG) Release() override {
        ULONG r = InterlockedDecrement(&m_ref);
        if (r == 0) delete this;
        return r;
    }

    // IPersist
    STDMETHODIMP GetClassID(CLSID* pClsID) override {
        if (!pClsID) return E_POINTER;
        *pClsID = CLSID_KaxcamVirtualCamera;
        return S_OK;
    }

    // IMediaFilter
    STDMETHODIMP Stop() override {
        EnterCriticalSection(&m_cs);
        m_state.store(State_Stopped, std::memory_order_release);
        KaxcamPin* pin = m_pin;
        LeaveCriticalSection(&m_cs);
        if (pin) {
            pin->StopStreaming();
        }
        return S_OK;
    }

    STDMETHODIMP Pause() override {
        EnterCriticalSection(&m_cs);
        const bool wasStopped = (m_state.load(std::memory_order_relaxed) == State_Stopped);
        m_state.store(State_Paused, std::memory_order_release);
        KaxcamPin* pin = m_pin;
        LeaveCriticalSection(&m_cs);

        if (wasStopped && pin) {
            HRESULT hr = pin->StartStreaming();
            if (FAILED(hr)) {
                EnterCriticalSection(&m_cs);
                m_state.store(State_Stopped, std::memory_order_release);
                LeaveCriticalSection(&m_cs);
                return hr;
            }
        }
        return S_OK;
    }

    STDMETHODIMP Run(REFERENCE_TIME tStart) override {
        EnterCriticalSection(&m_cs);
        const bool wasStopped = (m_state.load(std::memory_order_relaxed) == State_Stopped);
        m_tStart = tStart;
        m_state.store(State_Running, std::memory_order_release);
        KaxcamPin* pin = m_pin;
        LeaveCriticalSection(&m_cs);

        if (wasStopped && pin) {
            HRESULT hr = pin->StartStreaming();
            if (FAILED(hr)) {
                EnterCriticalSection(&m_cs);
                m_state.store(State_Stopped, std::memory_order_release);
                LeaveCriticalSection(&m_cs);
                return hr;
            }
        }
        return S_OK;
    }

    STDMETHODIMP GetState(DWORD, FILTER_STATE* State) override {
        if (!State) return E_POINTER;
        const FILTER_STATE st = m_state.load(std::memory_order_acquire);
        *State = st;
        return (st == State_Paused) ? VFW_S_CANT_CUE : S_OK;
    }

    STDMETHODIMP SetSyncSource(IReferenceClock* pClock) override {
        EnterCriticalSection(&m_cs);
        if (m_clock) m_clock->Release();
        m_clock = pClock;
        if (m_clock) m_clock->AddRef();
        LeaveCriticalSection(&m_cs);
        return S_OK;
    }

    STDMETHODIMP GetSyncSource(IReferenceClock** pClock) override {
        if (!pClock) return E_POINTER;
        EnterCriticalSection(&m_cs);
        *pClock = m_clock;
        if (m_clock) m_clock->AddRef();
        LeaveCriticalSection(&m_cs);
        return S_OK;
    }

    // IBaseFilter
    STDMETHODIMP EnumPins(IEnumPins** ppEnum) override {
        if (!ppEnum) return E_POINTER;
        *ppEnum = new (std::nothrow) PinEnum(m_pin);
        return *ppEnum ? S_OK : E_OUTOFMEMORY;
    }

    STDMETHODIMP FindPin(LPCWSTR Id, IPin** ppPin) override {
        if (!Id || !ppPin) return E_POINTER;
        if (std::wcscmp(Id, L"Capture") == 0 && m_pin != nullptr) {
            *ppPin = m_pin;
            m_pin->AddRef();
            return S_OK;
        }
        *ppPin = nullptr;
        return VFW_E_NOT_FOUND;
    }

    STDMETHODIMP QueryFilterInfo(FILTER_INFO* pInfo) override {
        if (!pInfo) return E_POINTER;
        EnterCriticalSection(&m_cs);
        wcsncpy_s(pInfo->achName, kFilterName, _TRUNCATE);
        pInfo->pGraph = m_graph;
        if (m_graph) m_graph->AddRef();
        LeaveCriticalSection(&m_cs);
        return S_OK;
    }

    STDMETHODIMP JoinFilterGraph(IFilterGraph* pGraph, LPCWSTR) override {
        EnterCriticalSection(&m_cs);
        m_graph = pGraph; // Weak reference per DirectShow contract (never AddRef pGraph!)
        LeaveCriticalSection(&m_cs);
        return S_OK;
    }

    STDMETHODIMP QueryVendorInfo(LPWSTR* pVendorInfo) override {
        if (!pVendorInfo) return E_POINTER;
        const wchar_t vendor[] = L"Kaxcav";
        auto* buf = static_cast<LPWSTR>(CoTaskMemAlloc(sizeof(vendor)));
        if (!buf) return E_OUTOFMEMORY;
        std::memcpy(buf, vendor, sizeof(vendor));
        *pVendorInfo = buf;
        return S_OK;
    }

    // IAMFilterMiscFlags
    STDMETHODIMP_(ULONG) GetMiscFlags() override {
        return AM_FILTER_MISC_FLAGS_IS_SOURCE;
    }

private:
    volatile LONG             m_ref;
    CRITICAL_SECTION          m_cs;
    std::atomic<FILTER_STATE> m_state;
    REFERENCE_TIME            m_tStart = 0;
    IReferenceClock*  m_clock;
    IFilterGraph*     m_graph;
    KaxcamPin*        m_pin;
};

// ---- KaxcamPin implementation ----

KaxcamPin::KaxcamPin(KaxcamFilter* parent) : m_filter(parent), m_spec(kFormats[0]) {
    std::memset(&m_mt, 0, sizeof(m_mt));
    FillFormatMediaType(m_spec, &m_mt);
    m_stopEvent = CreateEventW(nullptr, TRUE, FALSE, nullptr);
}

KaxcamPin::~KaxcamPin() {
    StopStreaming();
    Disconnect();
    CloseShm();
    FreeMediaTypeFields(m_mt);
    if (m_stopEvent) {
        CloseHandle(m_stopEvent);
        m_stopEvent = nullptr;
    }
}

STDMETHODIMP KaxcamPin::QueryInterface(REFIID riid, void** ppv) {
    if (!ppv) return E_POINTER;
    if (riid == IID_IUnknown || riid == IID_IPin) {
        *ppv = static_cast<IPin*>(this);
        AddRef();
        return S_OK;
    }
    if (riid == IID_IAMStreamConfig) {
        *ppv = static_cast<IAMStreamConfig*>(this);
        AddRef();
        return S_OK;
    }
    if (riid == IID_IKsPropertySet) {
        *ppv = static_cast<IKsPropertySet*>(this);
        AddRef();
        return S_OK;
    }
    if (riid == IID_IQualityControl) {
        *ppv = static_cast<IQualityControl*>(this);
        AddRef();
        return S_OK;
    }
    *ppv = nullptr;
    return E_NOINTERFACE;
}

STDMETHODIMP_(ULONG) KaxcamPin::AddRef()  { return m_filter->AddRef(); }
STDMETHODIMP_(ULONG) KaxcamPin::Release() { return m_filter->Release(); }

STDMETHODIMP KaxcamPin::Connect(IPin* pReceivePin, const AM_MEDIA_TYPE* pmt) {
    if (!pReceivePin) return E_POINTER;

    EnterCriticalSection(m_filter->LockPtr());
    if (m_filter->CurrentState() != State_Stopped) {
        LeaveCriticalSection(m_filter->LockPtr());
        return VFW_E_NOT_STOPPED;
    }
    if (m_connectedPin != nullptr) {
        LeaveCriticalSection(m_filter->LockPtr());
        return VFW_E_ALREADY_CONNECTED;
    }

    PIN_DIRECTION dir = PINDIR_OUTPUT;
    if (FAILED(pReceivePin->QueryDirection(&dir)) || dir != PINDIR_INPUT) {
        LeaveCriticalSection(m_filter->LockPtr());
        return VFW_E_INVALID_DIRECTION;
    }

    FormatSpec chosen = m_spec;
    AM_MEDIA_TYPE candidate{};
    bool connected = false;

    if (pmt != nullptr && pmt->majortype != GUID_NULL) {
        if (!ExtractSpecFromMediaType(pmt, &chosen)) {
            LeaveCriticalSection(m_filter->LockPtr());
            return VFW_E_TYPE_NOT_ACCEPTED;
        }
        if (SUCCEEDED(FillFormatMediaType(chosen, &candidate))) {
            if (SUCCEEDED(pReceivePin->ReceiveConnection(static_cast<IPin*>(this), &candidate))) {
                connected = true;
            } else {
                FreeMediaTypeFields(candidate);
            }
        }
    } else {
        // First try currently configured m_spec, then iterate all supported capabilities.
        if (SUCCEEDED(FillFormatMediaType(m_spec, &candidate))) {
            if (SUCCEEDED(pReceivePin->ReceiveConnection(static_cast<IPin*>(this), &candidate))) {
                chosen = m_spec;
                connected = true;
            } else {
                FreeMediaTypeFields(candidate);
            }
        }
        for (int i = 0; !connected && i < kFormatCount; ++i) {
            if (SUCCEEDED(FillFormatMediaType(kFormats[i], &candidate))) {
                if (SUCCEEDED(pReceivePin->ReceiveConnection(static_cast<IPin*>(this), &candidate))) {
                    chosen = kFormats[i];
                    connected = true;
                } else {
                    FreeMediaTypeFields(candidate);
                }
            }
        }
    }

    if (!connected) {
        LeaveCriticalSection(m_filter->LockPtr());
        return VFW_E_NO_ACCEPTABLE_TYPES;
    }

    IMemInputPin* memIn = nullptr;
    HRESULT hr = pReceivePin->QueryInterface(IID_IMemInputPin, reinterpret_cast<void**>(&memIn));
    if (FAILED(hr) || !memIn) {
        pReceivePin->Disconnect();
        FreeMediaTypeFields(candidate);
        LeaveCriticalSection(m_filter->LockPtr());
        return VFW_E_NO_TRANSPORT;
    }

    IMemAllocator* alloc = nullptr;
    if (FAILED(memIn->GetAllocator(&alloc)) || !alloc) {
        hr = CoCreateInstance(CLSID_MemoryAllocator, nullptr, CLSCTX_INPROC_SERVER, IID_IMemAllocator, reinterpret_cast<void**>(&alloc));
        if (FAILED(hr) || !alloc) {
            memIn->Release();
            pReceivePin->Disconnect();
            FreeMediaTypeFields(candidate);
            LeaveCriticalSection(m_filter->LockPtr());
            return VFW_E_NO_ALLOCATOR;
        }
    }

    ALLOCATOR_PROPERTIES req{}, actual{};
    memIn->GetAllocatorRequirements(&req);
    if (req.cbAlign < 16) req.cbAlign = 16;
    req.cBuffers = 4;
    req.cbBuffer = static_cast<long>(SampleBytesFor(chosen.width, chosen.height, chosen.isNV12));
    req.cbPrefix = 0;

    hr = alloc->SetProperties(&req, &actual);
    if (SUCCEEDED(hr)) {
        hr = memIn->NotifyAllocator(alloc, FALSE);
    }
    if (FAILED(hr)) {
        alloc->Release();
        memIn->Release();
        pReceivePin->Disconnect();
        FreeMediaTypeFields(candidate);
        LeaveCriticalSection(m_filter->LockPtr());
        return hr;
    }

    FreeMediaTypeFields(m_mt);
    m_mt           = candidate;
    m_spec         = chosen;
    m_connectedPin = pReceivePin;
    m_connectedPin->AddRef();
    m_memInput     = memIn;
    m_allocator    = alloc;
    LeaveCriticalSection(m_filter->LockPtr());
    return S_OK;
}

STDMETHODIMP KaxcamPin::ReceiveConnection(IPin*, const AM_MEDIA_TYPE*) {
    return E_UNEXPECTED; // Output pin initiates connections.
}

STDMETHODIMP KaxcamPin::Disconnect() {
    EnterCriticalSection(m_filter->LockPtr());
    if (m_filter->CurrentState() != State_Stopped) {
        LeaveCriticalSection(m_filter->LockPtr());
        return VFW_E_NOT_STOPPED;
    }
    if (!m_connectedPin) {
        LeaveCriticalSection(m_filter->LockPtr());
        return S_FALSE;
    }
    if (m_allocator) {
        m_allocator->Decommit();
        m_allocator->Release();
        m_allocator = nullptr;
    }
    if (m_memInput) {
        m_memInput->Release();
        m_memInput = nullptr;
    }
    m_connectedPin->Release();
    m_connectedPin = nullptr;
    LeaveCriticalSection(m_filter->LockPtr());
    return S_OK;
}

STDMETHODIMP KaxcamPin::ConnectedTo(IPin** pPin) {
    if (!pPin) return E_POINTER;
    EnterCriticalSection(m_filter->LockPtr());
    *pPin = m_connectedPin;
    if (m_connectedPin) {
        m_connectedPin->AddRef();
        LeaveCriticalSection(m_filter->LockPtr());
        return S_OK;
    }
    LeaveCriticalSection(m_filter->LockPtr());
    return VFW_E_NOT_CONNECTED;
}

STDMETHODIMP KaxcamPin::ConnectionMediaType(AM_MEDIA_TYPE* pmt) {
    if (!pmt) return E_POINTER;
    EnterCriticalSection(m_filter->LockPtr());
    if (!m_connectedPin) {
        LeaveCriticalSection(m_filter->LockPtr());
        return VFW_E_NOT_CONNECTED;
    }
    HRESULT hr = CopyMediaTypeFields(pmt, &m_mt);
    LeaveCriticalSection(m_filter->LockPtr());
    return hr;
}

STDMETHODIMP KaxcamPin::QueryPinInfo(PIN_INFO* pInfo) {
    if (!pInfo) return E_POINTER;
    pInfo->pFilter = static_cast<IBaseFilter*>(m_filter);
    pInfo->pFilter->AddRef();
    pInfo->dir = PINDIR_OUTPUT;
    wcsncpy_s(pInfo->achName, L"Capture", _TRUNCATE);
    return S_OK;
}

STDMETHODIMP KaxcamPin::QueryDirection(PIN_DIRECTION* pPinDir) {
    if (!pPinDir) return E_POINTER;
    *pPinDir = PINDIR_OUTPUT;
    return S_OK;
}

STDMETHODIMP KaxcamPin::QueryId(LPWSTR* Id) {
    if (!Id) return E_POINTER;
    const wchar_t name[] = L"Capture";
    auto* buf = static_cast<LPWSTR>(CoTaskMemAlloc(sizeof(name)));
    if (!buf) return E_OUTOFMEMORY;
    std::memcpy(buf, name, sizeof(name));
    *Id = buf;
    return S_OK;
}

STDMETHODIMP KaxcamPin::QueryAccept(const AM_MEDIA_TYPE* pmt) {
    FormatSpec tmp{};
    return ExtractSpecFromMediaType(pmt, &tmp) ? S_OK : S_FALSE;
}

STDMETHODIMP KaxcamPin::EnumMediaTypes(IEnumMediaTypes** ppEnum) {
    if (!ppEnum) return E_POINTER;
    *ppEnum = new (std::nothrow) MediaTypeEnum(0);
    return *ppEnum ? S_OK : E_OUTOFMEMORY;
}

STDMETHODIMP KaxcamPin::QueryInternalConnections(IPin**, ULONG*) {
    return E_NOTIMPL;
}

// IAMStreamConfig
STDMETHODIMP KaxcamPin::SetFormat(AM_MEDIA_TYPE* pmt) {
    if (!pmt) return E_POINTER;
    FormatSpec next{};
    if (!ExtractSpecFromMediaType(pmt, &next)) {
        return VFW_E_INVALIDMEDIATYPE;
    }
    EnterCriticalSection(m_filter->LockPtr());
    if (m_filter->CurrentState() != State_Stopped) {
        LeaveCriticalSection(m_filter->LockPtr());
        return VFW_E_NOT_STOPPED;
    }
    AM_MEDIA_TYPE updated{};
    HRESULT hr = FillFormatMediaType(next, &updated);
    if (FAILED(hr)) {
        LeaveCriticalSection(m_filter->LockPtr());
        return hr;
    }
    if (m_connectedPin != nullptr) {
        if (m_connectedPin->QueryAccept(&updated) != S_OK) {
            FreeMediaTypeFields(updated);
            LeaveCriticalSection(m_filter->LockPtr());
            return VFW_E_INVALIDMEDIATYPE;
        }
        HRESULT rcHr = m_connectedPin->ReceiveConnection(static_cast<IPin*>(this), &updated);
        if (FAILED(rcHr)) {
            FreeMediaTypeFields(updated);
            LeaveCriticalSection(m_filter->LockPtr());
            return rcHr;
        }
        if (m_allocator != nullptr && m_memInput != nullptr) {
            ALLOCATOR_PROPERTIES req{}, actual{};
            m_memInput->GetAllocatorRequirements(&req);
            if (req.cbAlign < 16) req.cbAlign = 16;
            req.cBuffers = 4;
            req.cbBuffer = static_cast<long>(SampleBytesFor(next.width, next.height, next.isNV12));
            req.cbPrefix = 0;
            HRESULT allocHr = m_allocator->SetProperties(&req, &actual);
            if (SUCCEEDED(allocHr)) {
                allocHr = m_memInput->NotifyAllocator(m_allocator, FALSE);
            }
            if (FAILED(allocHr)) {
                m_connectedPin->ReceiveConnection(static_cast<IPin*>(this), &m_mt);
                FreeMediaTypeFields(updated);
                LeaveCriticalSection(m_filter->LockPtr());
                return allocHr;
            }
        }
    }
    FreeMediaTypeFields(m_mt);
    m_mt   = updated;
    m_spec = next;
    LeaveCriticalSection(m_filter->LockPtr());
    return S_OK;
}

STDMETHODIMP KaxcamPin::GetFormat(AM_MEDIA_TYPE** ppmt) {
    if (!ppmt) return E_POINTER;
    auto* out = static_cast<AM_MEDIA_TYPE*>(CoTaskMemAlloc(sizeof(AM_MEDIA_TYPE)));
    if (!out) return E_OUTOFMEMORY;
    EnterCriticalSection(m_filter->LockPtr());
    HRESULT hr = CopyMediaTypeFields(out, &m_mt);
    LeaveCriticalSection(m_filter->LockPtr());
    if (FAILED(hr)) {
        CoTaskMemFree(out);
        *ppmt = nullptr;
        return hr;
    }
    *ppmt = out;
    return S_OK;
}

STDMETHODIMP KaxcamPin::GetNumberOfCapabilities(int* piCount, int* piSize) {
    if (!piCount || !piSize) return E_POINTER;
    *piCount = kFormatCount;
    *piSize  = sizeof(VIDEO_STREAM_CONFIG_CAPS);
    return S_OK;
}

STDMETHODIMP KaxcamPin::GetStreamCaps(int iIndex, AM_MEDIA_TYPE** ppmt, BYTE* pSCC) {
    if (!ppmt || !pSCC) return E_POINTER;
    if (iIndex < 0) return E_INVALIDARG;
    if (iIndex >= kFormatCount) return S_FALSE;

    const FormatSpec& spec = kFormats[iIndex];
    auto* mt = static_cast<AM_MEDIA_TYPE*>(CoTaskMemAlloc(sizeof(AM_MEDIA_TYPE)));
    if (!mt) return E_OUTOFMEMORY;
    HRESULT hr = FillFormatMediaType(spec, mt);
    if (FAILED(hr)) {
        CoTaskMemFree(mt);
        return hr;
    }

    auto* caps = reinterpret_cast<VIDEO_STREAM_CONFIG_CAPS*>(pSCC);
    std::memset(caps, 0, sizeof(VIDEO_STREAM_CONFIG_CAPS));
    caps->guid                 = FORMAT_VideoInfo;
    caps->VideoStandard        = AnalogVideo_None;
    caps->InputSize.cx         = spec.width;
    caps->InputSize.cy         = spec.height;
    caps->MinCroppingSize      = caps->InputSize;
    caps->MaxCroppingSize      = caps->InputSize;
    caps->CropGranularityX     = 2;
    caps->CropGranularityY     = 2;
    caps->MinOutputSize        = caps->InputSize;
    caps->MaxOutputSize        = caps->InputSize;
    caps->OutputGranularityX   = 2;
    caps->OutputGranularityY   = 2;
    caps->MinFrameInterval     = 10000000LL / 60;
    caps->MaxFrameInterval     = 10000000LL / 15;
    caps->MinBitsPerSecond     = static_cast<LONG>(SampleBytesFor(spec.width, spec.height, spec.isNV12) * 8u * 15u);
    caps->MaxBitsPerSecond     = static_cast<LONG>(SampleBytesFor(spec.width, spec.height, spec.isNV12) * 8u * 60u);

    *ppmt = mt;
    return S_OK;
}

// IKsPropertySet
STDMETHODIMP KaxcamPin::Get(REFGUID guidPropSet, DWORD dwPropID, LPVOID, DWORD, LPVOID pPropData, DWORD cbPropData, DWORD* pcbReturned) {
    if (guidPropSet != AMPROPSETID_Pin || dwPropID != AMPROPERTY_PIN_CATEGORY) {
        return E_PROP_SET_UNSUPPORTED;
    }
    if (!pPropData && pcbReturned) {
        *pcbReturned = sizeof(GUID);
        return S_OK;
    }
    if (!pPropData || cbPropData < sizeof(GUID)) {
        return E_UNEXPECTED;
    }
    *reinterpret_cast<GUID*>(pPropData) = PIN_CATEGORY_CAPTURE;
    if (pcbReturned) *pcbReturned = sizeof(GUID);
    return S_OK;
}

STDMETHODIMP KaxcamPin::QuerySupported(REFGUID guidPropSet, DWORD dwPropID, DWORD* pTypeSupport) {
    if (guidPropSet != AMPROPSETID_Pin || dwPropID != AMPROPERTY_PIN_CATEGORY) {
        return E_PROP_SET_UNSUPPORTED;
    }
    if (pTypeSupport) *pTypeSupport = KSPROPERTY_SUPPORT_GET;
    return S_OK;
}

HRESULT KaxcamPin::StartStreaming() {
    EnterCriticalSection(m_filter->LockPtr());
    if (!m_connectedPin || !m_allocator || !m_memInput) {
        LeaveCriticalSection(m_filter->LockPtr());
        return S_OK;
    }
    if (m_thread != nullptr) {
        LeaveCriticalSection(m_filter->LockPtr());
        return S_OK;
    }
    HRESULT hr = m_allocator->Commit();
    if (FAILED(hr)) {
        LeaveCriticalSection(m_filter->LockPtr());
        return hr;
    }
    ResetEvent(m_stopEvent);
    m_thread = CreateThread(nullptr, 0, &KaxcamPin::ThreadEntry, this, 0, nullptr);
    if (!m_thread) {
        m_allocator->Decommit();
        LeaveCriticalSection(m_filter->LockPtr());
        return E_FAIL;
    }
    LeaveCriticalSection(m_filter->LockPtr());
    return S_OK;
}

void KaxcamPin::StopStreaming() {
    SetEvent(m_stopEvent);

    EnterCriticalSection(m_filter->LockPtr());
    IMemAllocator* alloc = m_allocator;
    if (alloc) alloc->AddRef();
    HANDLE thread = m_thread;
    m_thread = nullptr;
    LeaveCriticalSection(m_filter->LockPtr());

    // Decommit outside lock so any blocked GetBuffer() wakes immediately with VFW_E_NOT_COMMITTED.
    if (alloc) {
        alloc->Decommit();
        alloc->Release();
    }
    if (thread) {
        WaitForSingleObject(thread, 5000);
        CloseHandle(thread);
    }
}

DWORD WINAPI KaxcamPin::ThreadEntry(LPVOID param) {
    static_cast<KaxcamPin*>(param)->PushLoop();
    return 0;
}

void KaxcamPin::CloseShm() {
    if (m_shmView) {
        UnmapViewOfFile(m_shmView);
        m_shmView = nullptr;
    }
    if (m_shmHandle) {
        CloseHandle(m_shmHandle);
        m_shmHandle = nullptr;
    }
}

bool KaxcamPin::TryReadShmToOutput(uint8_t* dst, const FormatSpec& spec) {
    if (!m_shmView) {
        m_shmHandle = OpenFileMappingW(FILE_MAP_READ, FALSE, kShmName);
        if (!m_shmHandle) {
            return false;
        }
        m_shmView = static_cast<const uint8_t*>(MapViewOfFile(m_shmHandle, FILE_MAP_READ, 0, 0, kShmTotalBytes));
        if (!m_shmView) {
            CloseHandle(m_shmHandle);
            m_shmHandle = nullptr;
            return false;
        }
    }

    const auto* hdr = reinterpret_cast<const KaxcamShmHeader*>(m_shmView);
    const LONG64 s1 = hdr->seq;
    _ReadWriteBarrier();
    if (s1 <= 0 || (s1 & 1LL) != 0) {
        return false;
    }
    if (hdr->magic != kShmMagic || hdr->version != kShmVersion) {
        return false;
    }
    const int srcW = static_cast<int>(hdr->width);
    const int srcH = static_cast<int>(hdr->height);
    const int64_t tsMs = hdr->timestampUnixMs;
    if (srcW <= 0 || srcH <= 0 || (srcW & 1) != 0 || (srcH & 1) != 0 ||
        srcW > static_cast<int>(kShmMaxW) || srcH > static_cast<int>(kShmMaxH)) {
        return false;
    }
    if (tsMs <= 0 || (CurrentUnixMs() - tsMs) > kStaleLimitMs) {
        return false;
    }

    const size_t srcBytes = (static_cast<size_t>(srcW) * srcH * 3u) / 2u;
    if (m_scratchI420.size() < srcBytes) {
        m_scratchI420.resize(srcBytes);
    }
    std::memcpy(m_scratchI420.data(), m_shmView + kShmHeaderSize, srcBytes);
    _ReadWriteBarrier();
    const LONG64 s2 = hdr->seq;
    if (s1 != s2) {
        return false;
    }

    ConvertI420ToOutput(m_scratchI420.data(), srcW, srcH, dst, spec.width, spec.height, spec.isNV12);
    return true;
}

void KaxcamPin::PushLoop() {
    EnterCriticalSection(m_filter->LockPtr());
    const FormatSpec spec = m_spec;
    IMemAllocator* alloc  = m_allocator;
    IMemInputPin*  memIn  = m_memInput;
    if (alloc) alloc->AddRef();
    if (memIn) memIn->AddRef();
    LeaveCriticalSection(m_filter->LockPtr());

    if (!alloc || !memIn) {
        if (alloc) alloc->Release();
        if (memIn) memIn->Release();
        return;
    }

    const ULONG sampleBytes = SampleBytesFor(spec.width, spec.height, spec.isNV12);
    const REFERENCE_TIME frameDuration = 10000000LL / spec.fps;
    const DWORD frameMs = static_cast<DWORD>(1000 / spec.fps);

    LARGE_INTEGER qpcFreq{}, qpcStart{};
    QueryPerformanceFrequency(&qpcFreq);
    QueryPerformanceCounter(&qpcStart);

    uint64_t sampleIndex = 0;
    uint64_t paceIndex   = 0;
    bool     wasRunning  = false;
    while (WaitForSingleObject(m_stopEvent, 0) == WAIT_TIMEOUT) {
        if (m_filter->CurrentState() != State_Running) {
            wasRunning = false;
            if (WaitForSingleObject(m_stopEvent, 15) != WAIT_TIMEOUT) {
                break;
            }
            continue;
        }
        if (!wasRunning) {
            QueryPerformanceCounter(&qpcStart);
            paceIndex  = 0;
            wasRunning = true;
        }

        IMediaSample* sample = nullptr;
        HRESULT hr = alloc->GetBuffer(&sample, nullptr, nullptr, 0);
        if (FAILED(hr) || !sample) {
            break;
        }

        BYTE* buf = nullptr;
        if (SUCCEEDED(sample->GetPointer(&buf)) && buf != nullptr && sample->GetSize() >= static_cast<long>(sampleBytes)) {
            if (!TryReadShmToOutput(buf, spec)) {
                WriteStandbyFrame(buf, spec.width, spec.height, spec.isNV12, sampleIndex);
            }
            sample->SetActualDataLength(static_cast<long>(sampleBytes));
            sample->SetSyncPoint(TRUE);

            REFERENCE_TIME rtStart = static_cast<REFERENCE_TIME>(sampleIndex) * frameDuration;
            REFERENCE_TIME rtEnd   = rtStart + frameDuration;
            sample->SetTime(&rtStart, &rtEnd);

            memIn->Receive(sample);
            ++sampleIndex;
        }
        sample->Release();
        ++paceIndex;

        // Precision frame pacing against monotonic QPC clock (never resets sampleIndex).
        LARGE_INTEGER qpcNow{};
        QueryPerformanceCounter(&qpcNow);
        const int64_t elapsedMs = ((qpcNow.QuadPart - qpcStart.QuadPart) * 1000LL) / qpcFreq.QuadPart;
        const int64_t targetMs  = (static_cast<int64_t>(paceIndex) * 1000LL) / spec.fps;
        if (targetMs > elapsedMs) {
            const DWORD waitMs = static_cast<DWORD>(targetMs - elapsedMs);
            if (WaitForSingleObject(m_stopEvent, waitMs) != WAIT_TIMEOUT) {
                break;
            }
        } else if (elapsedMs - targetMs > 200) {
            // Resync pacing clock if consumer stalled briefly without rewinding sample timestamps.
            qpcStart  = qpcNow;
            paceIndex = 0;
        } else {
            (void)frameMs;
        }
    }

    memIn->Release();
    alloc->Release();
}

// ---- ClassFactory & COM Registration ----

class KaxcamClassFactory final : public IClassFactory {
public:
    KaxcamClassFactory() : m_ref(1) { DllAddRef(); }
    ~KaxcamClassFactory() { DllRelease(); }

    STDMETHODIMP QueryInterface(REFIID riid, void** ppv) override {
        if (!ppv) return E_POINTER;
        if (riid == IID_IUnknown || riid == IID_IClassFactory) {
            *ppv = static_cast<IClassFactory*>(this);
            AddRef();
            return S_OK;
        }
        *ppv = nullptr;
        return E_NOINTERFACE;
    }
    STDMETHODIMP_(ULONG) AddRef() override { return InterlockedIncrement(&m_ref); }
    STDMETHODIMP_(ULONG) Release() override {
        ULONG r = InterlockedDecrement(&m_ref);
        if (r == 0) delete this;
        return r;
    }

    STDMETHODIMP CreateInstance(IUnknown* pUnkOuter, REFIID riid, void** ppv) override {
        if (!ppv) return E_POINTER;
        *ppv = nullptr;
        if (pUnkOuter != nullptr) return CLASS_E_NOAGGREGATION;
        auto* filter = new (std::nothrow) KaxcamFilter();
        if (!filter) return E_OUTOFMEMORY;
        HRESULT hr = filter->QueryInterface(riid, ppv);
        filter->Release();
        return hr;
    }

    STDMETHODIMP LockServer(BOOL fLock) override {
        if (fLock) DllAddRef();
        else DllRelease();
        return S_OK;
    }

private:
    volatile LONG m_ref;
};

HRESULT RegisterClsidInRegistry() {
    wchar_t modulePath[MAX_PATH]{};
    if (GetModuleFileNameW(g_hModule, modulePath, MAX_PATH) == 0) {
        return HRESULT_FROM_WIN32(GetLastError());
    }

    wchar_t clsidKeyPath[128]{};
    swprintf_s(clsidKeyPath, L"SOFTWARE\\Classes\\CLSID\\%s", kClsidStr);

    HKEY hClsid = nullptr;
    LSTATUS st = RegCreateKeyExW(HKEY_LOCAL_MACHINE, clsidKeyPath, 0, nullptr, 0, KEY_WRITE, nullptr, &hClsid, nullptr);
    if (st != ERROR_SUCCESS) return HRESULT_FROM_WIN32(st);

    RegSetValueExW(hClsid, nullptr, 0, REG_SZ,
        reinterpret_cast<const BYTE*>(kFilterName),
        static_cast<DWORD>(( std::wcslen(kFilterName) + 1 ) * sizeof(wchar_t)));

    HKEY hInproc = nullptr;
    st = RegCreateKeyExW(hClsid, L"InprocServer32", 0, nullptr, 0, KEY_WRITE, nullptr, &hInproc, nullptr);
    if (st == ERROR_SUCCESS) {
        RegSetValueExW(hInproc, nullptr, 0, REG_SZ,
            reinterpret_cast<const BYTE*>(modulePath),
            static_cast<DWORD>((std::wcslen(modulePath) + 1) * sizeof(wchar_t)));
        const wchar_t model[] = L"Both";
        RegSetValueExW(hInproc, L"ThreadingModel", 0, REG_SZ,
            reinterpret_cast<const BYTE*>(model),
            sizeof(model));
        RegCloseKey(hInproc);
    }
    RegCloseKey(hClsid);
    return HRESULT_FROM_WIN32(st);
}

void UnregisterClsidFromRegistry() {
    wchar_t inprocPath[160]{};
    swprintf_s(inprocPath, L"SOFTWARE\\Classes\\CLSID\\%s\\InprocServer32", kClsidStr);
    RegDeleteKeyW(HKEY_LOCAL_MACHINE, inprocPath);

    wchar_t clsidPath[128]{};
    swprintf_s(clsidPath, L"SOFTWARE\\Classes\\CLSID\\%s", kClsidStr);
    RegDeleteKeyW(HKEY_LOCAL_MACHINE, clsidPath);
}

} // namespace

BOOL APIENTRY DllMain(HMODULE hModule, DWORD reason, LPVOID) {
    if (reason == DLL_PROCESS_ATTACH) {
        g_hModule = hModule;
        DisableThreadLibraryCalls(hModule);
    }
    return TRUE;
}

STDAPI DllGetClassObject(REFCLSID rclsid, REFIID riid, LPVOID* ppv) {
    if (!ppv) return E_POINTER;
    *ppv = nullptr;
    if (rclsid != CLSID_KaxcamVirtualCamera) {
        return CLASS_E_CLASSNOTAVAILABLE;
    }
    auto* factory = new (std::nothrow) KaxcamClassFactory();
    if (!factory) return E_OUTOFMEMORY;
    HRESULT hr = factory->QueryInterface(riid, ppv);
    factory->Release();
    return hr;
}

STDAPI DllCanUnloadNow() {
    return (g_dllRefCount == 0) ? S_OK : S_FALSE;
}

STDAPI DllRegisterServer() {
    HRESULT hr = RegisterClsidInRegistry();
    if (FAILED(hr)) return hr;

    HRESULT hrCo = CoInitializeEx(nullptr, COINIT_APARTMENTTHREADED);
    IFilterMapper2* mapper = nullptr;
    hr = CoCreateInstance(CLSID_FilterMapper2, nullptr, CLSCTX_INPROC_SERVER, IID_IFilterMapper2, reinterpret_cast<void**>(&mapper));
    if (SUCCEEDED(hr) && mapper) {
        REGPINTYPES pinTypes[2] = {
            { &MEDIATYPE_Video, &MEDIASUBTYPE_NV12 },
            { &MEDIATYPE_Video, &MEDIASUBTYPE_YUY2 },
        };
        REGFILTERPINS2 pinReg{};
        pinReg.dwFlags             = REG_PINFLAG_B_OUTPUT;
        pinReg.cInstances          = 1;
        pinReg.nMediaTypes         = 2;
        pinReg.lpMediaType         = pinTypes;
        pinReg.nMediums            = 0;
        pinReg.lpMedium            = nullptr;
        pinReg.clsPinCategory      = &PIN_CATEGORY_CAPTURE;

        REGFILTER2 rf2{};
        rf2.dwVersion              = 2;
        rf2.dwMerit                = MERIT_DO_NOT_USE;
        rf2.cPins2                 = 1;
        rf2.rgPins2                = &pinReg;

        IMoniker* moniker = nullptr;
        hr = mapper->RegisterFilter(
            CLSID_KaxcamVirtualCamera,
            kFilterName,
            &moniker,
            &CLSID_VideoInputDeviceCategory,
            kFilterName,
            &rf2);
        if (moniker) moniker->Release();
        mapper->Release();
    }
    if (SUCCEEDED(hrCo)) CoUninitialize();
    return hr;
}

STDAPI DllUnregisterServer() {
    HRESULT hrCo = CoInitializeEx(nullptr, COINIT_APARTMENTTHREADED);
    IFilterMapper2* mapper = nullptr;
    if (SUCCEEDED(CoCreateInstance(CLSID_FilterMapper2, nullptr, CLSCTX_INPROC_SERVER, IID_IFilterMapper2, reinterpret_cast<void**>(&mapper))) && mapper) {
        mapper->UnregisterFilter(&CLSID_VideoInputDeviceCategory, kFilterName, CLSID_KaxcamVirtualCamera);
        mapper->Release();
    }
    if (SUCCEEDED(hrCo)) CoUninitialize();
    UnregisterClsidFromRegistry();
    return S_OK;
}
