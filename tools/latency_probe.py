#!/usr/bin/env python3
"""Mede a latência por frame do ffmpeg usado como decoder em pipe.

Reproduz as quatro configurações do spec (seção "Estágio de decode") com um
stream H.264 sintético e imprime a latência mediana de cada uma. A última linha
é a configuração que o kaxcam usa; o script sai com código 1 se ela passar do
orçamento.

Uso:
    tools/latency_probe.py [--size 1920x1080] [--fps 30] [--frames 90]
                           [--budget-ms 16] [--ffmpeg ffmpeg]

Requer ffmpeg com libx264 (só para gerar o stream de teste).
"""
import argparse
import os
import statistics
import struct
import subprocess
import sys
import tempfile
import threading
import time

AUD = b"\x00\x00\x00\x01\x09\xf0"


def make_stream(ffmpeg, w, h, fps, frames, path):
    subprocess.run(
        [ffmpeg, "-loglevel", "error", "-y", "-f", "lavfi", "-i", f"testsrc2=size={w}x{h}:rate={fps}",
         "-frames:v", str(frames), "-c:v", "libx264", "-preset", "veryfast", "-profile:v", "high",
         "-bf", "0", "-g", str(fps * 2), "-b:v", "8M", "-threads", "1",
         "-x264-params", "aud=0:repeat-headers=1:sliced-threads=0:slices=1", "-f", "h264", path],
        check=True)


def split_access_units(data):
    """Um access unit por frame: junta NALs até o primeiro VCL (tipo 1 ou 5)."""
    starts, i = [], 0
    while True:
        j = data.find(b"\x00\x00\x01", i)
        if j < 0:
            break
        starts.append((j - 1 if j > 0 and data[j - 1] == 0 else j, j + 3))
        i = j + 3
    aus, cur = [], b""
    for k, (begin, hdr) in enumerate(starts):
        end = starts[k + 1][0] if k + 1 < len(starts) else len(data)
        cur += data[begin:end]
        if data[hdr] & 0x1F in (1, 5):
            aus.append(cur)
            cur = b""
    return aus


def run(ffmpeg, aus, w, h, fps, *, nobuffer, framing, out_threads_1):
    vf = (f"crop='trunc(min(iw,ih*{w}/{h})/2)*2':'trunc(min(ih,iw*{h}/{w})/2)*2',"
          f"scale={w}:{h}:flags=lanczos:out_range=tv:out_color_matrix=bt709,format=yuv420p")
    cmd = [ffmpeg, "-hide_banner", "-loglevel", "error", "-nostdin"]
    if nobuffer:
        cmd += ["-fflags", "nobuffer"]
    cmd += ["-flags", "low_delay", "-probesize", "32", "-analyzeduration", "0", "-thread_type", "slice",
            "-f", "ivf" if framing == "ivf" else "h264", "-i", "pipe:0", "-vf", vf, "-fps_mode", "passthrough"]
    if out_threads_1:
        cmd += ["-threads", "1"]
    cmd += ["-f", "rawvideo", "pipe:1"]
    # stderr descartado: ao fechar o stdin, o AUD final vira um access unit vazio e o ffmpeg
    # registra "no frame!" uma vez. É esperado e inofensivo.
    proc = subprocess.Popen(cmd, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, bufsize=0)
    frame_size, outs = w * h * 3 // 2, []

    def reader():
        while True:
            got = 0
            while got < frame_size:
                chunk = proc.stdout.read(frame_size - got)
                if not chunk:
                    return
                got += len(chunk)
            outs.append(time.perf_counter())

    thread = threading.Thread(target=reader, daemon=True)
    thread.start()
    sends = []
    if framing == "ivf":
        proc.stdin.write(b"DKIF" + struct.pack("<HH4sHHIIII", 0, 32, b"H264", w, h, 1000, 1, 0, 0))
    for k, au in enumerate(aus):
        if framing == "raw":
            buf = au
        elif framing == "aud":
            buf = au + AUD
        else:
            buf = struct.pack("<IQ", len(au), k * 1000 // fps) + au
        sends.append(time.perf_counter())
        proc.stdin.write(buf)
        time.sleep(1 / fps)
    time.sleep(0.4)
    emitted = len(outs)
    proc.stdin.close()
    proc.wait()
    thread.join(2)
    lat = [(outs[k] - sends[k]) * 1000 for k in range(min(15, emitted), min(emitted, len(sends)))]
    return emitted, (statistics.median(lat) if lat else float("inf"))


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--size", default="1920x1080")
    ap.add_argument("--fps", type=int, default=30)
    ap.add_argument("--frames", type=int, default=90)
    ap.add_argument("--budget-ms", type=float, default=None, help="padrão: metade do intervalo de frame")
    ap.add_argument("--ffmpeg", default="ffmpeg")
    args = ap.parse_args()
    w, h = (int(v) for v in args.size.lower().split("x"))
    budget = args.budget_ms if args.budget_ms is not None else 500 / args.fps

    with tempfile.TemporaryDirectory() as tmp:
        path = os.path.join(tmp, "t.h264")
        make_stream(args.ffmpeg, w, h, args.fps, args.frames, path)
        with open(path, "rb") as fh:
            aus = split_access_units(fh.read())

    cases = [
        ("-fflags nobuffer (receita comum)", dict(nobuffer=True, framing="aud", out_threads_1=True)),
        ("h264 cru, sem AUD", dict(nobuffer=False, framing="raw", out_threads_1=True)),
        ("AUD, saída com threads padrão", dict(nobuffer=False, framing="aud", out_threads_1=False)),
        ("IVF, saída -threads 1", dict(nobuffer=False, framing="ivf", out_threads_1=True)),
        ("AUD + saída -threads 1 (kaxcam)", dict(nobuffer=False, framing="aud", out_threads_1=True)),
    ]
    print(f"{w}x{h}@{args.fps}, {len(aus)} frames, orçamento {budget:.1f} ms")
    final = None
    for name, kw in cases:
        emitted, median = run(args.ffmpeg, aus, w, h, args.fps, **kw)
        note = "" if emitted == len(aus) else f"  <- só {emitted}/{len(aus)} frames saíram antes do EOF"
        print(f"  {name:36s} mediana {median:8.1f} ms{note}")
        final = (emitted, median)
    emitted, median = final
    if emitted != len(aus) or median > budget:
        print("FALHA: a configuração do kaxcam não bate o orçamento neste ffmpeg.")
        return 1
    print("OK")
    return 0


if __name__ == "__main__":
    sys.exit(main())
