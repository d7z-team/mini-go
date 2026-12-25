import { startRuntimeWorker } from "@d7z-team/mini-go/worker";
import { SumU32Spec } from "./generated/ops.js";

startRuntimeWorker([
  {
    spec: SumU32Spec,
    execute(f) {
      let n = 0n;
      const { data, len, stride } = f.input(0);
      const view = new DataView(data.buffer, data.byteOffset, data.byteLength);
      for (let i = 0; i < len; i++) n += BigInt(view.getUint32(i * stride, true));
      f.setBits(0, n);
    },
  },
]);
