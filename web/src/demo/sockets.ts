/*
 * Stand-ins for the API's WebSockets in demo mode: the live events, which
 * the stand-in API sends when it changes the sample, a terminal and a
 * console that say they reach no machine, and logs that tick on.
 */
import type { S } from "./data";

type Listener = ((event: Event) => void) | null;

const encoder = new TextEncoder();
const bytes = (text: string) => encoder.encode(text).buffer;

/** One open stand-in socket, as much of a WebSocket as the interface uses. */
export class SampleSocket extends EventTarget {
  static readonly CONNECTING = 0;
  static readonly OPEN = 1;
  static readonly CLOSING = 2;
  static readonly CLOSED = 3;
  readonly CONNECTING = 0;
  readonly OPEN = 1;
  readonly CLOSING = 2;
  readonly CLOSED = 3;

  readyState = 0;
  binaryType: BinaryType = "blob";
  protocol = "";
  extensions = "";
  bufferedAmount = 0;
  onopen: Listener = null;
  onmessage: ((event: MessageEvent) => void) | null = null;
  onclose: ((event: CloseEvent) => void) | null = null;
  onerror: Listener = null;
  readonly url: string;
  private readonly sockets: Set<SampleSocket>;
  private timers: number[] = [];
  private typed = "";

  constructor(url: string, sockets: Set<SampleSocket>) {
    super();
    this.url = url;
    this.sockets = sockets;
    sockets.add(this);
    this.later(50, () => {
      this.readyState = 1;
      const open = new Event("open");
      this.onopen?.(open);
      this.dispatchEvent(open);
      this.greet();
    });
  }

  private get path() {
    return new URL(this.url).pathname;
  }

  private later(ms: number, f: () => void) {
    this.timers.push(window.setTimeout(f, ms));
  }

  /** Delivers data as a message, as text or bytes as the socket takes them. */
  deliver(data: string | ArrayBuffer) {
    if (this.readyState !== 1) {
      return;
    }
    const message = new MessageEvent("message", { data });
    this.onmessage?.(message);
    this.dispatchEvent(message);
  }

  private write(text: string) {
    this.deliver(bytes(text));
  }

  private greet() {
    if (this.path.endsWith("/terminal")) {
      this.write(
        "\x1b[33mThis is sample data: no machine is behind this terminal, so nothing typed runs.\x1b[0m\r\n\r\nsam@sample:~$ ",
      );
    } else if (this.path.endsWith("/console")) {
      this.write(
        "\x1b[33mThis is sample data: no machine is behind this console.\x1b[0m\r\n\r\nDebian GNU/Linux 13 sample ttyS0\r\n\r\nsample login: ",
      );
    } else if (this.path.endsWith("/logs") || this.path.includes("/logs?")) {
      let n = 0;
      const line = () =>
        `${new Date().toISOString()} sample[${String(4100 + n)}]: ${["handled GET /health in 3 ms", "handled GET /api/orders in 41 ms", "cache hit ratio 0.93", "handled POST /api/cart in 18 ms"][n++ % 4] ?? ""}\n`;
      this.write(
        Array.from({ length: 12 }, () => line()).join("") +
          "This is sample data: these lines are made up, and one more comes every few seconds.\n",
      );
      const tick = () => {
        this.write(line());
        this.later(3000, tick);
      };
      this.later(3000, tick);
    }
  }

  send(data: string | ArrayBufferLike | Blob | ArrayBufferView) {
    if (typeof data === "string" || data instanceof Blob) {
      return; // A terminal's new size, which nothing here uses.
    }
    const view = ArrayBuffer.isView(data)
      ? new Uint8Array(data.buffer, data.byteOffset, data.byteLength)
      : new Uint8Array(data);
    for (const char of new TextDecoder().decode(view)) {
      if (char === "\r") {
        const prompt = this.path.endsWith("/console")
          ? "sample login: "
          : "sam@sample:~$ ";
        this.write(
          this.typed.trim() === ""
            ? `\r\n${prompt}`
            : `\r\nsample: ${this.typed.trim()}: nothing runs in sample data\r\n${prompt}`,
        );
        this.typed = "";
      } else if (char === "\x7f") {
        if (this.typed !== "") {
          this.typed = this.typed.slice(0, -1);
          this.write("\b \b");
        }
      } else if (char >= " ") {
        this.typed += char;
        this.write(char);
      }
    }
  }

  close() {
    if (this.readyState >= 2) {
      return;
    }
    this.readyState = 3;
    for (const t of this.timers) {
      window.clearTimeout(t);
    }
    this.sockets.delete(this);
    const closed = new CloseEvent("close", {
      code: 1000,
      reason: "",
      wasClean: true,
    });
    this.onclose?.(closed);
    this.dispatchEvent(closed);
  }
}

/** The open sockets, and a way to send every live one an event. */
export function sampleSockets() {
  const sockets = new Set<SampleSocket>();
  return {
    open: (url: string) => new SampleSocket(url, sockets),
    broadcast: (event: S["Event"]) => {
      for (const socket of sockets) {
        if (socket.url.includes("/api/v1/events")) {
          socket.deliver(JSON.stringify(event));
        }
      }
    },
  };
}
