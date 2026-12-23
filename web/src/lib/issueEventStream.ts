import { apiBaseURL } from "./api";
import { queryClient } from "./query";
import { createEventSource, isRelayActive, wasRelayMode, type EventSourceLike } from "./relay";
import { projectActivityRunEvent } from "./activityEvents";
import { streamedRunEventTypes } from "./runEventStream";
import type { RunEvent } from "./types";

export function subscribeIssueEvents(options: {
  issueId: string;
  onEvent: (event: RunEvent) => void;
  onIssueChanged?: () => void;
}): () => void {
  if (typeof EventSource === "undefined" && !isRelayActive() && !wasRelayMode()) {
    return () => {};
  }
  let source: EventSourceLike | null | undefined;
  let reconnectTimer: ReturnType<typeof setTimeout> | undefined;
  let stopped = false;
  let reconnectAttempt = 0;

  const connect = () => {
    if (stopped) return;
    const current = createEventSource(
      `${apiBaseURL}/issues/${encodeURIComponent(options.issueId)}/events`
    );
    if (!current) return;
    source = current;

    const listener = (raw: Event) => {
      if (stopped || source !== current) return;
      const data = (raw as MessageEvent<string>).data;
      if (!data) return;
      try {
        const event = projectActivityRunEvent(JSON.parse(data));
        if (event) {
          if (event.event_type === "approval.requested") {
            void queryClient.invalidateQueries({ queryKey: ["approvals"] });
            void queryClient.invalidateQueries({ queryKey: ["instance-approvals"] });
          }
          options.onEvent(event);
        }
      } catch {
        // A malformed event must not stop later task-level invalidations.
      }
    };
    for (const type of streamedRunEventTypes) current.addEventListener(type, listener);
    current.addEventListener("issue.changed", () => {
      if (stopped || source !== current) return;
      options.onIssueChanged?.();
    });
    current.addEventListener("open", () => {
      if (source !== current) return;
      reconnectAttempt = 0;
    });
    current.addEventListener("error", () => {
      if (stopped || source !== current || reconnectTimer) return;
      current.close();
      source = undefined;
      reconnectAttempt += 1;
      reconnectTimer = setTimeout(() => {
        reconnectTimer = undefined;
        connect();
      }, Math.min(5_000, 250 * 2 ** Math.min(4, reconnectAttempt - 1)));
    });
  };

  connect();
  return () => {
    stopped = true;
    source?.close();
    if (reconnectTimer) clearTimeout(reconnectTimer);
  };
}
