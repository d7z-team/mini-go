export async function exerciseBreakpoint(debug, fixture) {
  const { breakpoints } = await debug.request("setBreakpoints", {
    source: { path: fixture.Source },
    breakpoints: [{ line: fixture.Line }],
  });
  if (!breakpoints[0].verified) throw new Error("unbound source breakpoint");
  await debug.request("configurationDone");
  let stopped = false;
  for await (const event of debug.watch(AbortSignal.timeout(10_000))) {
    if (event.event === "stopped") {
      if (stopped) throw new Error("repeated stop in the same inline expression");
      const thread = { threadId: event.body.threadId };
      const stack = await debug.request("stackTrace", thread);
      const top = stack.stackFrames[0];
      if (
        event.body.reason !== fixture.StopReason ||
        stack.stackFrames.length !== 3 ||
        top?.source?.path !== fixture.Source ||
        top.line !== fixture.Line
      )
        throw new Error("unexpected debug stop");
      stopped = true;
      await debug.request("continue", thread);
    }
    if (event.event === "terminated" && stopped) return;
  }
  throw new Error("execution did not stop at the breakpoint and run to completion");
}
