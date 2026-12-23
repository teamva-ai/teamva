const STORAGE_KEY = "teamva-desktop-notifications";

export function notificationsSupported(): boolean {
  return typeof window !== "undefined" && "Notification" in window;
}

export function desktopNotificationsEnabled(): boolean {
  if (!notificationsSupported()) return false;
  try {
    return localStorage.getItem(STORAGE_KEY) === "on" && Notification.permission === "granted";
  } catch {
    return false;
  }
}

export async function setDesktopNotificationsEnabled(enabled: boolean): Promise<boolean> {
  if (!notificationsSupported()) return false;
  if (!enabled) {
    try {
      localStorage.setItem(STORAGE_KEY, "off");
    } catch {
      // ignore
    }
    return false;
  }
  let permission = Notification.permission;
  if (permission === "default") {
    permission = await Notification.requestPermission();
  }
  const granted = permission === "granted";
  try {
    localStorage.setItem(STORAGE_KEY, granted ? "on" : "off");
  } catch {
    // ignore
  }
  return granted;
}

/**
 * Fires an OS-level desktop notification only when enabled and the window is
 * hidden or unfocused, avoiding noise while the user is actively viewing Teamva.
 */
export function notifyIfUnfocused(
  title: string,
  body: string,
  options: { tag?: string; onClick?: () => void } = {}
): void {
  if (!desktopNotificationsEnabled()) return;
  if (typeof document !== "undefined" && !document.hidden && document.hasFocus()) {
    return;
  }
  try {
    const n = new Notification(title, {
      body,
      tag: options.tag
    });
    n.onclick = () => {
      try {
        window.focus();
      } catch {
        // ignore
      }
      options.onClick?.();
      n.close();
    };
  } catch {
    // Ignore restricted notification environments.
  }
}
