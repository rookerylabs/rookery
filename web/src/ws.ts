export type WsEnvelope = {
  type: string;
  data?: unknown;
};

export type WsStatus = "connecting" | "open" | "closed" | "reconnecting";

export type WsFailureInfo = {
  code: number;
  consecutiveFailures: number;
};

export type ChannelOptions = {
  url?: string;
  onMessage?: (env: WsEnvelope) => void;
  onStatus?: (status: WsStatus) => void;
  onAuthFailure?: (info: WsFailureInfo) => void;
  maxConsecutiveFailures?: number;
};

const MAX_BACKOFF_MS = 30000;
const DEFAULT_MAX_CONSECUTIVE_FAILURES = 20;

export function wsUrlFromLocation(): string {
  const proto = window.location.protocol === "https:" ? "wss:" : "ws:";
  return `${proto}//${window.location.host}/api/ws`;
}

function isAuthCloseCode(code: number): boolean {
  return code === 1008 || code === 4401 || code === 4403;
}

/**
 * Open a WS channel to /api/ws with auto-reconnect and jittered backoff.
 * Backoff starts at ~1s, doubles with +/-20% jitter, caps at 30s, resets after hello.
 * Stops reconnecting on auth close codes or repeated immediate failures without hello.
 */
export function openChannel(opts: ChannelOptions = {}): { close(): void } {
  const url = opts.url ?? wsUrlFromLocation();
  const maxFailures = opts.maxConsecutiveFailures ?? DEFAULT_MAX_CONSECUTIVE_FAILURES;
  let closed = false;
  let backoffMs = 1000;
  let consecutiveFailures = 0;
  let timer: ReturnType<typeof setTimeout> | null = null;
  let ws: WebSocket | null = null;

  function failChannel(code: number) {
    closed = true;
    opts.onStatus?.("closed");
    opts.onAuthFailure?.({ code, consecutiveFailures });
  }

  function scheduleReconnect() {
    if (closed) return;
    opts.onStatus?.("reconnecting");
    const jitterFactor = 0.8 + Math.random() * 0.4;
    const delay = Math.min(MAX_BACKOFF_MS, Math.max(100, Math.round(backoffMs * jitterFactor)));
    backoffMs = Math.min(backoffMs * 2, MAX_BACKOFF_MS);
    timer = setTimeout(() => {
      timer = null;
      connect();
    }, delay);
  }

  function connect() {
    if (closed) return;
    opts.onStatus?.("connecting");
    let receivedHello = false;
    try {
      ws = new WebSocket(url);
    } catch {
      consecutiveFailures += 1;
      if (consecutiveFailures >= maxFailures) {
        failChannel(1006);
        return;
      }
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
        // Successful handshake — reset backoff and failure counter.
        receivedHello = true;
        consecutiveFailures = 0;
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
      if (!receivedHello) {
        consecutiveFailures += 1;
      }
      if (isAuthCloseCode(ev.code) || consecutiveFailures >= maxFailures) {
        failChannel(ev.code);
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
