import { v4 } from "uuid";
export interface WorkCondition {
  join?: "and" | "or";
  conditions?: WorkCondition[];
  field?: string;
  operator?: string;
  value?: string;
}
export interface WorkQuery {
  search?: string;
  from?: string;
  until?: string;
  filter?: WorkCondition;
  include_changes?: boolean;
  offset?: number;
  limit?: number;
}
export interface WorkRecord {
  id: string;
  kind: string;
  action: string;
  actor_type: string;
  actor_id: string;
  object_type: string;
  object_id: string;
  object_version: number;
  title: string;
  project_id: string;
  run_id: string;
  parent_id: string;
  request_id: string;
  client_id: string;
  page_id: string;
  entry_type: string;
  sequence: number;
  outcome: string;
  occurred_at: string;
  received_at: string;
  finished_at: string;
  error_code: string;
  refs: Record<string, unknown>;
  before: Record<string, unknown>;
  after: Record<string, unknown>;
}
export interface WorkLink {
  kind: string;
  id: string;
  title: string;
  url: string;
  deleted: boolean;
}
export interface WorkDetail {
  record: WorkRecord;
  children: WorkRecord[];
  links: WorkLink[];
}
export interface WorkPage {
  items: WorkRecord[];
  total: number;
}
export interface WorkFilter {
  id: string;
  name: string;
  query: WorkQuery;
}
export interface WorkHeatmapDay {
  date: string;
  count: number;
}
export interface WorkHeatmap {
  days: WorkHeatmapDay[];
  total: number;
  active_days: number;
  current_streak: number;
  start_date: string;
  end_date: string;
}

export function formatLocalDateKey(date: Date): string {
  const year = date.getFullYear();
  const month = String(date.getMonth() + 1).padStart(2, "0");
  const day = String(date.getDate()).padStart(2, "0");
  return `${year}-${month}-${day}`;
}

export function parseLocalDateKey(dateKey: string): Date | null {
  const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(dateKey);
  if (!match) return null;
  const year = Number(match[1]);
  const month = Number(match[2]);
  const day = Number(match[3]);
  const d = new Date(year, month - 1, day, 0, 0, 0, 0);
  if (
    !Number.isFinite(d.getTime()) ||
    d.getFullYear() !== year ||
    d.getMonth() !== month - 1 ||
    d.getDate() !== day
  ) {
    return null;
  }
  return d;
}

export function localDayRangeISO(dateKey: string): { from: string; until: string } | null {
  const start = parseLocalDateKey(dateKey);
  if (!start) return null;
  const end = new Date(start.getFullYear(), start.getMonth(), start.getDate(), 23, 59, 59, 999);
  return {
    from: start.toISOString(),
    until: end.toISOString()
  };
}

export function heatmapLevel(count: number, maxCount: number): 0 | 1 | 2 | 3 | 4 {
  if (count <= 0) return 0;
  if (maxCount <= 4) return Math.min(4, count) as 1 | 2 | 3 | 4;
  const ratio = count / maxCount;
  if (ratio <= 0.25) return 1;
  if (ratio <= 0.5) return 2;
  if (ratio <= 0.75) return 3;
  return 4;
}
export interface AssistantSession {
  id: string;
  agent_id: string;
  title: string;
  created_at: string;
  updated_at: string;
}
export interface AssistantMessage {
  id: string;
  session_id: string;
  author_kind: string;
  body: string;
  run_id: string;
  status: string;
  created_at: string;
}
export const workFields = [
  "action",
  "project_id",
  "object_type",
  "object_id",
  "actor_type",
  "outcome",
  "client_id",
  "page_id",
  "entry_type",
  "agent_id",
  "graph_id",
  "node_id",
  "issue_id",
  "fork_message_id",
  "parent_id",
  "agent_revision_id",
  "run_id",
  "request_id",
  "title",
  "id",
  "from_project_id",
  "to_project_id",
  "from_issue_id",
  "to_issue_id",
  "from_graph_id",
  "to_graph_id",
  "from_node_id",
  "to_node_id"
];

export function cleanWorkCondition(value: WorkCondition): WorkCondition | undefined {
  if (value.join) {
    const conditions = (value.conditions ?? [])
      .map(cleanWorkCondition)
      .filter((v): v is WorkCondition => Boolean(v));
    return conditions.length ? { join: value.join, conditions } : undefined;
  }
  return value.field && value.operator && value.value
    ? { field: value.field, operator: value.operator, value: value.value }
    : undefined;
}

// Non-authentication identifiers; never reuse any session/device credential.
let clientID = "";
const pageID = v4();
export function workClientHeaders(): Record<string, string> {
  if (!clientID) {
    try {
      clientID = localStorage.getItem("teamva-work-client") ?? "";
    } catch {
      /* private storage */
    }
    if (!/^[a-zA-Z0-9_-]{1,100}$/.test(clientID)) clientID = v4();
    try {
      localStorage.setItem("teamva-work-client", clientID);
    } catch {
      /* memory identifier */
    }
  }
  const desktop =
    typeof window !== "undefined" &&
    (window.location.protocol === "wails:" || ("runtime" in window && "go" in window));
  return {
    "X-Work-Client": clientID,
    "X-Work-Page": pageID,
    "X-Work-Entry": desktop ? "wails" : "browser"
  };
}
