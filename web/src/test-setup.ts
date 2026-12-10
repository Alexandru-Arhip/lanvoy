import { cleanup } from "@testing-library/react";
import { afterEach, vi } from "vitest";

// Each test starts from an empty page; Vitest does not do this on its own
// because its globals are off.
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

// Views keep a WebSocket open for live state; tests have no core to reach.
class QuietWebSocket {
  onopen: (() => void) | null = null;
  onmessage: (() => void) | null = null;
  onclose: (() => void) | null = null;
  close() {
    // Nothing to close.
  }
}
vi.stubGlobal("WebSocket", QuietWebSocket);

// jsdom has no media queries; the system asks for the light theme. Set on
// the window itself, so unstubbing the globals after each test keeps it.
Object.defineProperty(window, "matchMedia", {
  value: (query: string) => ({
    matches: false,
    media: query,
    addEventListener: () => undefined,
    removeEventListener: () => undefined,
  }),
});
