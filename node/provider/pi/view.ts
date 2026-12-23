import type { ProviderView } from "../view";

// Pi's native JSONL RPC events are normalized in the Go adapter into Teamva's
// shared semantic events (output.delta, output.snapshot, reasoning.snapshot,
// provider.tool, approval.requested, context.compaction, usage.updated).
export default {
  materialize() {
    return false;
  },
  projection() {
    return () => undefined;
  }
} satisfies ProviderView;
