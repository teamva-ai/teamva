let relayStateVersion = $state(0);

export function trackRelayState(): void {
  void relayStateVersion;
}

export function bumpRelayState(): void {
  relayStateVersion += 1;
}
