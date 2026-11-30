import { exerciseBreakpoint } from "/debug.js";
import { createRuntime } from "/browser/index.js";
import { attachDebugSession } from "/browser/tools.js";

try {
  const [image, symbols, sources, breakpoint] = await Promise.all([
    fetch("/image").then((r) => r.arrayBuffer()),
    fetch("/symbols").then((r) => r.arrayBuffer()),
    fetch("/sources").then((r) => r.json()),
    fetch("/breakpoint").then((r) => r.json()),
  ]);
  const vm = await createRuntime(image, { symbols: new Uint8Array(symbols) });
  try {
    const debug = await attachDebugSession(vm, { sources });
    try {
      await exerciseBreakpoint(debug, breakpoint);
    } finally {
      await debug.dispose();
    }
  } finally {
    await vm.close();
  }
  globalThis.__miniGoResult = true;
} catch (error) {
  globalThis.__miniGoError = String(error?.stack ?? error);
}
