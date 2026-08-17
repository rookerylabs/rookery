export type WsEnvelope = {
  type: string;
  data?: unknown;
};

export type WsStatus = "connecting" | "open" | "closed" | "reconnecting";

export type ChannelOptions = {
  url?: string;
  onMessage?: (env: WsEnvelope) => void;
  onStatus?: (status: WsStatus) => void;
};

export function wsUrlFromLocation(): string {
  const proto = window.location.protocol === "https:" ? "wss:" : "ws:";
  return `${proto}//${window.location.host}/api/ws`;
}

/**
 * Open a WS channel to /api/ws with auto-reconnect.
 * Backoff starts at ~1s, doubles, caps at 30s, resets after a hello.
 */
export function openChannel(opts: ChannelOptions = {}): { close(): void } {
  const url = opts.url ?? wsUrlFromLocation();
  let closed = false;
  let backoffMs = 1000;
  let timer: ReturnType<typeof setTimeout> | null = null;
  let ws: WebSocket | null = null;

  function scheduleReconnect() {
    if (closed) return;
    opts.onStatus?.("reconnecting");
    const delay = backoffMs;
    backoffMs = Math.min(backoffMs * 2, 30000);
    timer = setTimeout(() => {
      timer = null;
      connect();
    }, delay);
  }

  function connect() {
    if (closed) return;
    opts.onStatus?.("connecting");
    try {
      ws = new WebSocket(url);
    } catch {
      scheduleReconnect();
      return;
    }

    ws.addEventListener("open", () => {
      opts.onStatus?.("open");
    });

    ws.addEventListener("message", (ev: MessageEvent) => {
      let env: WsEnvelope;
      try {
        env = JSON.parse(ev.data as string) as WsEnvelope;
      } catch {
        return;
      }
      if (env.type === "hello") {
        // Successful handshake — reset backoff to start value.
        backoffMs = 1000;
      }
      opts.onMessage?.(env);
    });

    ws.addEventListener("close", (ev: CloseEvent) => {
      ws = null;
      if (closed) {
        opts.onStatus?.("closed");
        return;
      }
      // Normal close (1000) without explicit client close is treated as abnormal — reconnect.
      // Also code 1005 (no status) is abnormal. Only explicit close() sets closed=true.
      // For tests, any close while not closed should reconnect.
      // Check if it was a normal closure initiated by server? Still reconnect unless we explicitly closed.
      // Use clean flag: if ev.wasClean and code 1000, we still consider it abnormal for persistent channel.
      // But we respect explicit close only.
      if (ev.code === 1000 && ev.wasClean && closed) {
        opts.onStatus?.("closed");
        return;
      }
      scheduleReconnect();
    });

    ws.addEventListener("error", () => {
      // error will be followed by close — let close handler schedule reconnect
    });
  }

  connect();

  return {
    close() {
      if (closed) return;
      closed = true;
      if (timer) {
        clearTimeout(timer);
        timer = null;
      }
      try {
        ws?.close(1000, "client close");
      } catch {
        // ignore
      }
      ws = null;
      opts.onStatus?.("closed");
    },
  };
}
