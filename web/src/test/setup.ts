import "@testing-library/jest-dom/vitest";
import { vi } from "vitest";

// Node 25+ defines an uninitialized global `localStorage` getter unless
// `--localstorage-file` or `--no-experimental-webstorage` is passed, shadowing
// jsdom's Storage implementation. Install a standard compliant in-memory
// Storage whenever `localStorage.clear` is missing.
function createMemoryStorage(): Storage {
  const store = new Map<string, string>();
  return {
    get length() {
      return store.size;
    },
    clear() {
      store.clear();
    },
    getItem(key: string) {
      return store.has(String(key)) ? store.get(String(key))! : null;
    },
    key(index: number) {
      return Array.from(store.keys())[index] ?? null;
    },
    removeItem(key: string) {
      store.delete(String(key));
    },
    setItem(key: string, value: string) {
      store.set(String(key), String(value));
    }
  };
}

if (typeof window !== "undefined" && typeof window.localStorage?.clear !== "function") {
  const storage = createMemoryStorage();
  Object.defineProperty(window, "localStorage", { value: storage, configurable: true, writable: true });
  Object.defineProperty(globalThis, "localStorage", { value: storage, configurable: true, writable: true });
}
if (typeof window !== "undefined" && typeof window.sessionStorage?.clear !== "function") {
  const session = createMemoryStorage();
  Object.defineProperty(window, "sessionStorage", { value: session, configurable: true, writable: true });
  Object.defineProperty(globalThis, "sessionStorage", { value: session, configurable: true, writable: true });
}

window.scrollTo = vi.fn();
// jsdom 不实现 scrollIntoView；IssuePanel 的搜索定位 effect 会在异步时序里
// 调用它，缺失时会产生 unhandled rejection 并让 vitest 以 exit 1 结束
//（即使 159 个测试全部通过）。这里统一打桩，保证测试进程干净退出。
Element.prototype.scrollIntoView = vi.fn();
// jsdom 也不实现 Pointer Events 的捕获 API，图对话的拖动与缩放需要它们。
Element.prototype.setPointerCapture = vi.fn();
Element.prototype.releasePointerCapture = vi.fn();
Element.prototype.hasPointerCapture = vi.fn(() => false);
