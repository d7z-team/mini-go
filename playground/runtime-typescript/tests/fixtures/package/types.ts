import {
  createRuntime,
  values,
  type Runtime,
  type Snapshot,
  type WorkerProvider,
} from "@d7z-team/mini-go";
import { connectRPC, type RPCConnection } from "@d7z-team/mini-go/rpc";
import { attachDebugSession } from "@d7z-team/mini-go/tools";

const provider: WorkerProvider = { call: ({ payload }) => ({ payload, consumed: async () => {} }) };
async function run(image: Uint8Array): Promise<Snapshot> {
  const vm: Runtime = await createRuntime(image);
  try {
    await attachDebugSession(vm);
    return await vm.start("default", [values.int(42n)]).result;
  } finally {
    await vm.close();
  }
}
async function rpc(url: string): Promise<RPCConnection> {
  return connectRPC(url);
}
void [provider, run, rpc];
