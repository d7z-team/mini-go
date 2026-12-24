import { startRuntimeWorker } from "@d7z-team/mini-go/worker";
import { SumU32Spec } from "./generated/ops.js";

startRuntimeWorker([
  {
    spec: SumU32Spec,
    execute(f) {
      let n = 0n;
      for (let i = 0; i < f.len(0); i++) n += f.read(0, i);
      f.setBits(0, n);
    },
  },
]);
