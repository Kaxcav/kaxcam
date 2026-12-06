// vcam_verify.cpp — End-to-end Windows DirectShow CI verification harness for kaxcam-vcam.dll.
// Verifies:
// 1. `ICreateDevEnum(CLSID_VideoInputDeviceCategory)` enumerates "kaxcam" (exact path Discord/Chrome use).
// 2. Output pin reports `PIN_CATEGORY_CAPTURE` via `IKsPropertySet` and 8 formats via `IAMStreamConfig`.
// 3. Connecting a custom DirectShow sink pin + starting `IBaseFilter::Run` delivers live NV12 frames
//    read from `Local\KaxcamSharedFrame` written by `kaxcam.exe` (or test writer).

#define NOMINMAX
#include <windows.h>
#include <dshow.h>
#include <dvdmedia.h>
#include <initguid.h>

#include <cstdio>
#include <cstdint>
#include <cstring>
#include <cwchar>

#pragma comment(lib, "strmiids.lib")
#pragma comment(lib, "ole32.lib")
#pragma comment(lib, "oleaut32.lib")
#pragma comment(lib, "uuid.lib")

namespace {

class TestSinkPin final : public IPin, public IMemInputPin {
public:
    TestSinkPin() : m_ref(1), m_connected(nullptr), m_alloc(nullptr), m_frames(0), m_firstLuma(0) {
        m_frameEvt = CreateEventW(nullptr, TRUE, FALSE, nullptr);
    }
    ~TestSinkPin() {
        if (m_alloc) m_alloc->Release();
        if (m_connected) m_connected->Release();
        if (m_frameEvt) CloseHandle(m_frameEvt);
    }

    HANDLE FrameEvent() const { return m_frameEvt; }
    LONG FrameCount() const { return m_frames; }
    uint8_t FirstLuma() const { return m_firstLuma; }

    STDMETHODIMP QueryInterface(REFIID riid, void** ppv) override {
        if (!ppv) return E_POINTER;
        if (riid == IID_IUnknown || riid == IID_IPin) {
            *ppv = static_cast<IPin*>(this);
            AddRef();
            return S_OK;
        }
        if (riid == IID_IMemInputPin) {
            *ppv = static_cast<IMemInputPin*>(this);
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

    // IPin
    STDMETHODIMP Connect(IPin*, const AM_MEDIA_TYPE*) override { return E_NOTIMPL; }
    STDMETHODIMP ReceiveConnection(IPin* pConnector, const AM_MEDIA_TYPE* pmt) override {
        if (!pConnector || !pmt) return E_POINTER;
        if (m_connected) return VFW_E_ALREADY_CONNECTED;
        m_connected = pConnector;
        m_connected->AddRef();
        return S_OK;
    }
    STDMETHODIMP Disconnect() override {
        if (m_connected) {
            m_connected->Release();
            m_connected = nullptr;
        }
        return S_OK;
    }
    STDMETHODIMP ConnectedTo(IPin** pPin) override {
        if (!pPin) return E_POINTER;
        *pPin = m_connected;
        if (m_connected) {
            m_connected->AddRef();
            return S_OK;
        }
        return VFW_E_NOT_CONNECTED;
    }
    STDMETHODIMP ConnectionMediaType(AM_MEDIA_TYPE*) override { return E_NOTIMPL; }
    STDMETHODIMP QueryPinInfo(PIN_INFO* pInfo) override {
        if (!pInfo) return E_POINTER;
        std::memset(pInfo, 0, sizeof(PIN_INFO));
        pInfo->dir = PINDIR_INPUT;
        return S_OK;
    }
    STDMETHODIMP QueryDirection(PIN_DIRECTION* pPinDir) override {
        if (!pPinDir) return E_POINTER;
        *pPinDir = PINDIR_INPUT;
        return S_OK;
    }
    STDMETHODIMP QueryId(LPWSTR*) override { return E_NOTIMPL; }
    STDMETHODIMP QueryAccept(const AM_MEDIA_TYPE*) override { return S_OK; }
    STDMETHODIMP EnumMediaTypes(IEnumMediaTypes**) override { return E_NOTIMPL; }
    STDMETHODIMP QueryInternalConnections(IPin**, ULONG*) override { return E_NOTIMPL; }
    STDMETHODIMP EndOfStream() override { return S_OK; }
    STDMETHODIMP BeginFlush() override { return S_OK; }
    STDMETHODIMP EndFlush() override { return S_OK; }
    STDMETHODIMP NewSegment(REFERENCE_TIME, REFERENCE_TIME, double) override { return S_OK; }

    // IMemInputPin
    STDMETHODIMP GetAllocator(IMemAllocator** ppAllocator) override {
        if (!ppAllocator) return E_POINTER;
        *ppAllocator = nullptr;
        return VFW_E_NO_ALLOCATOR; // Let output pin create standard CLSID_MemoryAllocator.
    }
    STDMETHODIMP NotifyAllocator(IMemAllocator* pAllocator, BOOL) override {
        if (m_alloc) m_alloc->Release();
        m_alloc = pAllocator;
        if (m_alloc) m_alloc->AddRef();
        return S_OK;
    }
    STDMETHODIMP GetAllocatorRequirements(ALLOCATOR_PROPERTIES* pProps) override {
        if (!pProps) return E_POINTER;
        std::memset(pProps, 0, sizeof(ALLOCATOR_PROPERTIES));
        pProps->cbAlign = 16;
        return S_OK;
    }
    STDMETHODIMP Receive(IMediaSample* pSample) override {
        if (!pSample) return E_POINTER;
        BYTE* ptr = nullptr;
        if (SUCCEEDED(pSample->GetPointer(&ptr)) && ptr != nullptr && pSample->GetActualDataLength() > 0) {
            m_firstLuma = ptr[0];
            if (InterlockedIncrement(&m_frames) >= 3) {
                SetEvent(m_frameEvt);
            }
        }
        return S_OK;
    }
    STDMETHODIMP ReceiveMultiple(IMediaSample** pSamples, long nSamples, long* nSamplesProcessed) override {
        long n = 0;
        for (; n < nSamples; ++n) {
            Receive(pSamples[n]);
        }
        if (nSamplesProcessed) *nSamplesProcessed = n;
        return S_OK;
    }
    STDMETHODIMP ReceiveCanBlock() override { return S_FALSE; }

private:
    volatile LONG  m_ref;
    IPin*          m_connected;
    IMemAllocator* m_alloc;
    HANDLE         m_frameEvt;
    volatile LONG  m_frames;
    volatile uint8_t m_firstLuma;
};

} // namespace

int main() {
    HRESULT hr = CoInitializeEx(nullptr, COINIT_MULTITHREADED);
    if (FAILED(hr)) {
        std::fprintf(stderr, "FAIL: CoInitializeEx 0x%08lx\n", static_cast<unsigned long>(hr));
        return 1;
    }

    ICreateDevEnum* devEnum = nullptr;
    hr = CoCreateInstance(CLSID_SystemDeviceEnum, nullptr, CLSCTX_INPROC_SERVER, IID_ICreateDevEnum, reinterpret_cast<void**>(&devEnum));
    if (FAILED(hr) || !devEnum) {
        std::fprintf(stderr, "FAIL: CLSID_SystemDeviceEnum 0x%08lx\n", static_cast<unsigned long>(hr));
        return 1;
    }

    IEnumMoniker* enumMon = nullptr;
    hr = devEnum->CreateClassEnumerator(CLSID_VideoInputDeviceCategory, &enumMon, 0);
    devEnum->Release();
    if (hr != S_OK || !enumMon) {
        std::fprintf(stderr, "FAIL: CreateClassEnumerator returned 0x%08lx (no video input devices)\n", static_cast<unsigned long>(hr));
        return 1;
    }

    IBaseFilter* kaxcamFilter = nullptr;
    IMoniker* mon = nullptr;
    while (enumMon->Next(1, &mon, nullptr) == S_OK) {
        IPropertyBag* bag = nullptr;
        if (SUCCEEDED(mon->BindToStorage(nullptr, nullptr, IID_IPropertyBag, reinterpret_cast<void**>(&bag))) && bag) {
            VARIANT var;
            VariantInit(&var);
            if (SUCCEEDED(bag->Read(L"FriendlyName", &var, nullptr)) && var.vt == VT_BSTR && var.bstrVal != nullptr) {
                std::printf("Found camera device: %ls\n", var.bstrVal);
                if (std::wcscmp(var.bstrVal, L"kaxcam") == 0 && !kaxcamFilter) {
                    mon->BindToObject(nullptr, nullptr, IID_IBaseFilter, reinterpret_cast<void**>(&kaxcamFilter));
                }
            }
            VariantClear(&var);
            bag->Release();
        }
        mon->Release();
    }
    enumMon->Release();

    if (!kaxcamFilter) {
        std::fprintf(stderr, "FAIL: 'kaxcam' was not enumerated in CLSID_VideoInputDeviceCategory!\n");
        return 1;
    }

    IEnumPins* enumPins = nullptr;
    kaxcamFilter->EnumPins(&enumPins);
    IPin* outPin = nullptr;
    if (!enumPins || enumPins->Next(1, &outPin, nullptr) != S_OK || !outPin) {
        std::fprintf(stderr, "FAIL: kaxcam output pin missing\n");
        return 1;
    }
    enumPins->Release();

    // Verify PIN_CATEGORY_CAPTURE.
    IKsPropertySet* ks = nullptr;
    GUID pinCat{};
    DWORD retBytes = 0;
    if (FAILED(outPin->QueryInterface(IID_IKsPropertySet, reinterpret_cast<void**>(&ks))) ||
        FAILED(ks->Get(AMPROPSETID_Pin, AMPROPERTY_PIN_CATEGORY, nullptr, 0, &pinCat, sizeof(pinCat), &retBytes)) ||
        pinCat != PIN_CATEGORY_CAPTURE) {
        std::fprintf(stderr, "FAIL: PIN_CATEGORY_CAPTURE check failed\n");
        return 1;
    }
    ks->Release();

    // Verify IAMStreamConfig capabilities.
    IAMStreamConfig* sc = nullptr;
    int capCount = 0, capSize = 0;
    if (FAILED(outPin->QueryInterface(IID_IAMStreamConfig, reinterpret_cast<void**>(&sc))) ||
        FAILED(sc->GetNumberOfCapabilities(&capCount, &capSize)) || capCount != 8) {
        std::fprintf(stderr, "FAIL: IAMStreamConfig capability count = %d, want 8\n", capCount);
        return 1;
    }
    sc->Release();

    // Connect sink pin, run filter, and verify frames arrive from kaxcam-vcam.dll!
    auto* sink = new TestSinkPin();
    hr = outPin->Connect(static_cast<IPin*>(sink), nullptr);
    if (FAILED(hr)) {
        std::fprintf(stderr, "FAIL: IPin::Connect failed 0x%08lx\n", static_cast<unsigned long>(hr));
        return 1;
    }

    hr = kaxcamFilter->Run(0);
    if (FAILED(hr)) {
        std::fprintf(stderr, "FAIL: IBaseFilter::Run failed 0x%08lx\n", static_cast<unsigned long>(hr));
        return 1;
    }

    DWORD wres = WaitForSingleObject(sink->FrameEvent(), 4000);
    kaxcamFilter->Stop();
    outPin->Disconnect();
    sink->Disconnect();

    const LONG frames = sink->FrameCount();
    const unsigned luma = static_cast<unsigned>(sink->FirstLuma());
    std::printf("Delivered %ld frames (first luma byte = %u)\n", frames, luma);

    sink->Release();
    outPin->Release();
    kaxcamFilter->Release();
    CoUninitialize();

    if (wres != WAIT_OBJECT_0 || frames < 3) {
        std::fprintf(stderr, "FAIL: timed out waiting for frames from kaxcam-vcam.dll\n");
        return 1;
    }
    // kaxcam.exe Go standby writes Y=24 into Local\KaxcamSharedFrame (vs DLL fallback Y=22).
    if (luma != 24u) {
        std::fprintf(stderr, "FAIL: expected shared-memory luma Y=24 from kaxcam.exe, got Y=%u\n", luma);
        return 1;
    }
    std::printf("vcam_verify: OK\n");
    return 0;
}
