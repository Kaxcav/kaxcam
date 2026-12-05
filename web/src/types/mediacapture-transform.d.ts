/**
 * MediaStreamTrackProcessor (W3C mediacapture-transform): presente no Chrome, ausente da lib.dom
 * do TypeScript. A existência em tempo de execução é checada pela página antes de usar.
 */
interface MediaStreamTrackProcessorInit {
  track: MediaStreamTrack
  maxBufferSize?: number
}

declare class MediaStreamTrackProcessor {
  constructor(init: MediaStreamTrackProcessorInit)
  readonly readable: ReadableStream<VideoFrame>
}
