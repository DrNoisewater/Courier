// Runs on the audio thread: hands over raw samples in ~50 ms blocks, untouched.
class CourierTap extends AudioWorkletProcessor {
  constructor() {
    super();
    this.size = Math.round(sampleRate / 20);
    this.reset(1);
  }
  reset(channels) {
    this.at = 0;
    this.buf = Array.from({ length: channels }, () => new Float32Array(this.size));
  }
  process(inputs) {
    const input = inputs[0];
    if (!input.length) return true;
    const channels = Math.min(2, input.length);
    if (channels !== this.buf.length) this.reset(channels);
    for (let i = 0; i < input[0].length; i++) {
      for (let c = 0; c < channels; c++) this.buf[c][this.at] = input[c][i];
      if (++this.at === this.size) {
        this.port.postMessage(this.buf, this.buf.map((b) => b.buffer));
        this.reset(channels);
      }
    }
    return true;
  }
}
registerProcessor("courier-tap", CourierTap);
