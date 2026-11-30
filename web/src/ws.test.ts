import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createEventDispatcher, openChannel, wsUrlFromLocation } from "./ws";

type StubSocket = {
  url: string;
  readyState: number;
  close: ReturnType<typeof vi.fn>;
  listeners: Record<string, ((ev: any) => void)[]>;
  trigger: (event: string, ev?: any) => void;
  addEventListener: (event: string, fn: (ev: any) => void) => void;
};

function createStubWebSocket() {
  const instances: StubSocket[] = [];
  // Use function for `new` support; cast to avoid TS `this` errors.
  const Stub: any = vi.fn(function (url: string) {
    const inst: any = {
      url,
      readyState: 0,
      close: vi.fn(),
      listeners: {} as Record<string, ((ev: any) => void)[]>,
      trigger(event: string, ev: any = {}) {
        (inst.listeners[event] || []).forEach((fn: (ev: any) => void) => fn(ev));
      },
      addEventListener(event: string, fn: (ev: any) => void) {
        inst.listeners[event] = inst.listeners[event] || [];
        inst.listeners[event].push(fn);
      },
    };
    inst.removeEventListener = () => {};
    instances.push(inst as StubSocket);
    return inst;
  });
  return { Stub: Stub as unknown as typeof WebSocket, instances };
}

describe("ws client", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.spyOn(Math, "random").mockReturnValue(0.5);
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("derives correct URL for http and https", () => {
    const origLocation = (globalThis as any).window?.location;
    const fakeWindow: any = { location: { protocol: "http:", host: "example.com:7665" } };
    vi.stubGlobal("window", fakeWindow);
    expect(wsUrlFromLocation()).toBe("ws://example.com:7665/api/ws");
    fakeWindow.location = { protocol: "https:", host: "example.com" } as any;
    expect(wsUrlFromLocation()).toBe("wss://example.com/api/ws");
    if (origLocation !== undefined) {
      vi.stubGlobal("window", { location: origLocation } as any);
    } else {
      vi.unstubAllGlobals();
    }
  });

  it("hello resets backoff", async () => {
    const { Stub, instances } = createStubWebSocket();
    vi.stubGlobal("WebSocket", Stub);

    const onMessage = vi.fn();
    const ch = openChannel({ url: "ws://test/api/ws", onMessage });
    expect(instances.length).toBe(1);
    instances[0].trigger("open", {});
    instances[0].trigger("message", { data: JSON.stringify({ type: "hello", data: { version: "1" } }) });
    expect(onMessage).toHaveBeenCalledWith({ type: "hello", data: { version: "1" } });

    instances[0].trigger("close", { code: 1006, wasClean: false });
    expect(instances.length).toBe(1);
    vi.advanceTimersByTime(999);
    expect(instances.length).toBe(1);
    vi.advanceTimersByTime(1);
    expect(instances.length).toBe(2);
    ch.close();
  });

  it("abnormal close schedules reconnect with growing delay", () => {
    const { Stub, instances } = createStubWebSocket();
    vi.stubGlobal("WebSocket", Stub);
    const ch = openChannel({ url: "ws://test/api/ws" });
    instances[0].trigger("close", { code: 1006, wasClean: false });
    vi.advanceTimersByTime(1000);
    expect(instances.length).toBe(2);
    instances[1].trigger("close", { code: 1006, wasClean: false });
    vi.advanceTimersByTime(1999);
    expect(instances.length).toBe(2);
    vi.advanceTimersByTime(1);
    expect(instances.length).toBe(3);
    instances[2].trigger("close", { code: 1006, wasClean: false });
    vi.advanceTimersByTime(4000);
    expect(instances.length).toBe(4);
    for (let i = 0; i < 10; i++) {
      instances[instances.length - 1].trigger("close", { code: 1006, wasClean: false });
      vi.advanceTimersByTime(30000);
    }
    expect(instances.length).toBe(14);
    instances[instances.length - 1].trigger("close", { code: 1006, wasClean: false });
    vi.advanceTimersByTime(29999);
    expect(instances.length).toBe(14);
    vi.advanceTimersByTime(1);
    expect(instances.length).toBe(15);
    ch.close();
  });

  it("explicit close stops reconnection", () => {
    const { Stub, instances } = createStubWebSocket();
    vi.stubGlobal("WebSocket", Stub);
    const ch = openChannel({ url: "ws://test/api/ws" });
    expect(instances.length).toBe(1);
    ch.close();
    expect(instances[0].close).toHaveBeenCalled();
    instances[0].trigger("close", { code: 1000, wasClean: true });
    vi.advanceTimersByTime(5000);
    expect(instances.length).toBe(1);
  });

  it("messages dispatch to onMessage by type", () => {
    const { Stub, instances } = createStubWebSocket();
    vi.stubGlobal("WebSocket", Stub);
    const onMessage = vi.fn();
    const ch = openChannel({ url: "ws://test/api/ws", onMessage });
    instances[0].trigger("message", { data: JSON.stringify({ type: "pong", data: { n: 1 } }) });
    expect(onMessage).toHaveBeenCalledWith({ type: "pong", data: { n: 1 } });
    instances[0].trigger("message", { data: JSON.stringify({ type: "error", data: { message: "x" } }) });
    expect(onMessage).toHaveBeenCalledWith({ type: "error", data: { message: "x" } });
    ch.close();
  });

  it("caps backoff at 30s", () => {
    const { Stub, instances } = createStubWebSocket();
    vi.stubGlobal("WebSocket", Stub);
    const ch = openChannel({ url: "ws://test/api/ws" });
    for (let i = 0; i < 6; i++) {
      const last = instances[instances.length - 1];
      last.trigger("close", { code: 1006, wasClean: false });
      vi.advanceTimersByTime(30000);
    }
    expect(instances.length).toBe(7);
    const last = instances[instances.length - 1];
    last.trigger("close", { code: 1006, wasClean: false });
    vi.advanceTimersByTime(30000);
    expect(instances.length).toBe(8);
    ch.close();
  });

  it("applies randomized jitter to reconnect backoff", () => {
    const { Stub, instances } = createStubWebSocket();
    vi.stubGlobal("WebSocket", Stub);
    vi.spyOn(Math, "random").mockReturnValue(0);
    const ch = openChannel({ url: "ws://test/api/ws" });
    instances[0].trigger("close", { code: 1006, wasClean: false });
    vi.advanceTimersByTime(799);
    expect(instances.length).toBe(1);
    vi.advanceTimersByTime(1);
    expect(instances.length).toBe(2);
    ch.close();
  });

  it("stops reconnecting and calls onAuthFailure on auth close code", () => {
    const { Stub, instances } = createStubWebSocket();
    vi.stubGlobal("WebSocket", Stub);
    const onAuthFailure = vi.fn();
    const statuses: string[] = [];
    const ch = openChannel({
      url: "ws://test/api/ws",
      onAuthFailure,
      onStatus: (s) => statuses.push(s),
    });
    instances[0].trigger("close", { code: 4401, wasClean: true });
    expect(onAuthFailure).toHaveBeenCalledWith({ code: 4401, consecutiveFailures: 1 });
    expect(statuses[statuses.length - 1]).toBe("closed");
    vi.advanceTimersByTime(60000);
    expect(instances.length).toBe(1);
    ch.close();
  });

  it("stops infinite retries after maxConsecutiveFailures without hello", () => {
    const { Stub, instances } = createStubWebSocket();
    vi.stubGlobal("WebSocket", Stub);
    const onAuthFailure = vi.fn();
    const ch = openChannel({
      url: "ws://test/api/ws",
      maxConsecutiveFailures: 3,
      onAuthFailure,
    });
    instances[0].trigger("close", { code: 1006, wasClean: false });
    vi.advanceTimersByTime(1000);
    expect(instances.length).toBe(2);
    instances[1].trigger("close", { code: 1006, wasClean: false });
    vi.advanceTimersByTime(2000);
    expect(instances.length).toBe(3);
    instances[2].trigger("close", { code: 1006, wasClean: false });
    expect(onAuthFailure).toHaveBeenCalledWith({ code: 1006, consecutiveFailures: 3 });
    vi.advanceTimersByTime(60000);
    expect(instances.length).toBe(3);
    ch.close();
  });

  it("debounces units.changed, resources.changed, and nodes.changed events", () => {
    const onUnitsChanged = vi.fn();
    const onResourcesChanged = vi.fn();
    const onNodesChanged = vi.fn();
    const dispatcher = createEventDispatcher({
      onUnitsChanged,
      onResourcesChanged,
      onNodesChanged,
    });

    // Burst of units.changed collapses into one debounced call
    dispatcher.handle({ type: "units.changed" });
    vi.advanceTimersByTime(100);
    dispatcher.handle({ type: "units.changed" });
    vi.advanceTimersByTime(149);
    expect(onUnitsChanged).not.toHaveBeenCalled();
    vi.advanceTimersByTime(1);
    expect(onUnitsChanged).toHaveBeenCalledTimes(1);
    expect(onResourcesChanged).not.toHaveBeenCalled();
    expect(onNodesChanged).not.toHaveBeenCalled();

    // resources.changed triggers only resources refresh
    dispatcher.handle({ type: "resources.changed" });
    vi.advanceTimersByTime(150);
    expect(onResourcesChanged).toHaveBeenCalledTimes(1);
    expect(onUnitsChanged).toHaveBeenCalledTimes(1);

    // nodes.changed triggers units, resources, and nodes refreshes
    dispatcher.handle({ type: "nodes.changed" });
    vi.advanceTimersByTime(150);
    expect(onUnitsChanged).toHaveBeenCalledTimes(2);
    expect(onResourcesChanged).toHaveBeenCalledTimes(2);
    expect(onNodesChanged).toHaveBeenCalledTimes(1);

    // Unrelated events are ignored, and dispose cancels pending refreshes
    dispatcher.handle({ type: "hello" });
    dispatcher.handle({ type: "units.changed" });
    dispatcher.dispose();
    vi.advanceTimersByTime(500);
    expect(onUnitsChanged).toHaveBeenCalledTimes(2);
  });
});
