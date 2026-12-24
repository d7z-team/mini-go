import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { createRuntime } from "@d7z-team/mini-go";
import { createDebugSession } from "@d7z-team/mini-go/tools";

import { exerciseBreakpoint } from "./debug.mjs";

const fixture = new URL("./public/", import.meta.url);
const image = await readFile(new URL("image.json", fixture));
const replacement = await readFile(new URL("replacement.json", fixture));
const symbols = await readFile(new URL("symbols.json", fixture));
const sources = JSON.parse(await readFile(new URL("sources.json", fixture)));
const breakpoint = JSON.parse(await readFile(new URL("breakpoint.json", fixture)));
await assert.rejects(createDebugSession(replacement, { symbols, sources }), {
  code: "invalid_symbols",
});
const debug = await createDebugSession(image, { symbols, sources });
try {
  await exerciseBreakpoint(debug, breakpoint);
} finally {
  await debug.dispose();
}
const vm = await createRuntime(image);
try {
  const call = vm.start("default");
  assert.equal((await call.result).roots[0].data.Integer, 42n);
  await call.settled;
} finally {
  await vm.close();
}

// The trusted worker retains its bindings across a patch. Other instructions fall back.
const custom = await createRuntime(await readFile(new URL("o0.json", fixture)), {
  workerUrl: new URL("./compiled/worker.js", import.meta.url),
});
try {
  for (const level of [0, 2]) {
    if (level) await custom.patch(await readFile(new URL("o2.json", fixture)));
    for (const [entry, expected] of [
      ["main", 106n],
      ["mixed", 0n],
    ]) {
      const call = custom.start(entry);
      assert.equal((await call.result).roots[0].data.Integer, expected);
      await call.settled;
    }
  }
} finally {
  await custom.close();
}
