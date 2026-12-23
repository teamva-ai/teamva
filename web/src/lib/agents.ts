import type { Agent, AgentService } from "./types";

/**
 * Returns true when the agent is the built-in general assistant (Lumi).
 */
export function isGeneralAgent(agent: Pick<Agent, "system_role"> | null | undefined): boolean {
  return agent?.system_role === "general";
}

/**
 * Returns true when an agent is enabled and bound to an agent service (ready to run).
 */
export function isAgentConfigured(
  agent: Pick<Agent, "agent_service_id" | "status"> | null | undefined
): boolean {
  return Boolean(agent && agent.status !== "disabled" && agent.agent_service_id?.trim());
}

/**
 * Extracts the advertised model IDs from an AgentService's capabilities map.
 */
export function serviceModels(service: Pick<AgentService, "capabilities"> | null | undefined): string[] {
  const raw = service?.capabilities?.models;
  if (!Array.isArray(raw)) return [];
  return raw.filter((item): item is string => typeof item === "string" && item.trim().length > 0);
}
