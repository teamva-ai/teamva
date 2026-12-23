export type ComposerTriggerKind = "file" | "skill";

export type ComposerTriggerMatch = {
  kind: ComposerTriggerKind;
  start: number;
  end: number;
  query: string;
};

/**
 * Detects `#file` or `/skill` triggers immediately before the caret.
 * Intentionally ignores `@` so Teamva's structured `@Agent` mention flow stays untouched.
 */
export function detectComposerTrigger(text: string, caret: number): ComposerTriggerMatch | null {
  const safeCaret = Math.max(0, Math.min(caret, text.length));
  const prefix = text.slice(0, safeCaret);
  const fileMatch = /(?:^|[\s(])#([^\s#]*)$/.exec(prefix);
  if (fileMatch) {
    const query = fileMatch[1] ?? "";
    return { kind: "file", start: safeCaret - query.length - 1, end: safeCaret, query };
  }
  const skillMatch = /(?:^|[\s(])\/([^\s#/]*)$/.exec(prefix);
  if (skillMatch) {
    const query = skillMatch[1] ?? "";
    return { kind: "skill", start: safeCaret - query.length - 1, end: safeCaret, query };
  }
  return null;
}

export function applyTriggerReplacement(
  text: string,
  match: ComposerTriggerMatch,
  replacement: string
): { text: string; caret: number } {
  const before = text.slice(0, match.start);
  const after = text.slice(match.end);
  const needsSpace = after.length === 0 || !/^\s/.test(after);
  const inserted = replacement + (needsSpace ? " " : "");
  return {
    text: before + inserted + after,
    caret: before.length + inserted.length
  };
}
