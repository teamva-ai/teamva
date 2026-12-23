import { describe, expect, it } from "vitest";
import { applyTriggerReplacement, detectComposerTrigger } from "./composerTriggers";

describe("composerTriggers (#file and /skill)", () => {
  it("detects #file and /skill without colliding with @Agent", () => {
    expect(detectComposerTrigger("Check #src/app", 14)).toEqual({
      kind: "file",
      start: 6,
      end: 14,
      query: "src/app"
    });
    expect(detectComposerTrigger("Use /hall", 9)).toEqual({
      kind: "skill",
      start: 4,
      end: 9,
      query: "hall"
    });
    expect(detectComposerTrigger("Ask @Codex to fix", 10)).toBeNull();
  });

  it("replaces the trigger span cleanly and preserves trailing text", () => {
    const m = detectComposerTrigger("Read #hello please", 11)!;
    const res = applyTriggerReplacement("Read #hello please", m, "`/tmp/hello.txt`");
    expect(res.text).toBe("Read `/tmp/hello.txt` please");
    expect(res.caret).toBe("Read `/tmp/hello.txt`".length);
  });
});
