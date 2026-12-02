import React, { useCallback, useEffect, useState } from "react";
import {
  AddNodePayload,
  APIToken,
  AuthState,
  AuthStatus,
  GPUDevice,
  ManagedNode,
  MeshConfigSummary,
  MeshConfigUpdate,
  MeshPeer,
  MeshProviderStatus,
  MeshResponse,
  MeshStatus,
  NodeInventory,
  Resource,
  sanitizeHexColor,
  SSHFingerprint,
  SSHFingerprintResponse,
  TOTPSetupResponse,
  Unit,
} from "./lib";

export type {
  AddNodePayload,
  APIToken,
  AuthState,
  AuthStatus,
  ManagedNode,
  MeshConfigSummary,
  MeshConfigUpdate,
  MeshPeer,
  MeshProviderStatus,
  MeshResponse,
  MeshStatus,
  NodeInventory,
  SSHFingerprint,
  SSHFingerprintResponse,
  TOTPSetupResponse,
  Unit,
};

export class ApiError extends Error {
  status: number;
  totpRequired?: boolean;

  constructor(message: string, status: number, totpRequired?: boolean) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    if (totpRequired !== undefined) {
      this.totpRequired = totpRequired;
    }
  }
}

export type ApiContextValue = {
  auth: AuthState;
  setAuth: React.Dispatch<React.SetStateAction<AuthState>>;
  toast: (message: string, error?: boolean) => void;
};

export const ApiContext = React.createContext<ApiContextValue | null>(null);

export function useApiContext() {
  const ctx = React.useContext(ApiContext);
  if (!ctx) throw new Error("missing api context");
  return ctx;
}

type AuthSetter = React.Dispatch<React.SetStateAction<AuthState>>;

export async function request<T>(
  path: string,
  opts: RequestInit = {},
  setAuth?: AuthSetter,
): Promise<{ status: number; body: T }> {
  const headers = new Headers(opts.headers);
  if (!headers.has("X-Rookery-Request")) {
    headers.set("X-Rookery-Request", "1");
  }
  const isBinaryOrForm =
    opts.body instanceof FormData ||
    opts.body instanceof Blob ||
    opts.body instanceof ArrayBuffer ||
    ArrayBuffer.isView(opts.body);
  if (opts.body !== undefined && !isBinaryOrForm && !headers.has("Content-Type")) {
    headers.set("Content-Type", "application/json");
  }
  const res = await fetch(path, { ...opts, headers });
  const isCredentialCheck =
    path === "/api/login" ||
    path === "/api/me/totp/enable" ||
    path === "/api/me/totp/disable";
  if (res.status === 401 && !isCredentialCheck) {
    setAuth?.((a) => ({ ...a, authenticated: false }));
    throw new Error("authentication required");
  }
  const body = (await res.json().catch(() => ({}))) as T & { error?: string; totpRequired?: boolean };
  if (res.status === 401 && path !== "/api/login" && body.error === "authentication required") {
    setAuth?.((a) => ({ ...a, authenticated: false }));
    throw new Error("authentication required");
  }
  if (!res.ok && res.status !== 422) {
    throw new ApiError(body.error || `${res.status} ${res.statusText}`, res.status, body.totpRequired);
  }
  return { status: res.status, body };
}

export type LoginResult =
  | { ok: true; username?: string; role?: string; onboarding?: boolean }
  | { ok: false; error: string; totpRequired?: boolean };

export async function login(username: string, password: string, totp?: string): Promise<LoginResult> {
  const payload: { username: string; password: string; totp?: string } = { username, password };
  const cleanTotp = totp?.trim();
  if (cleanTotp) {
    payload.totp = cleanTotp;
  }
  try {
    const { body } = await request<{ authenticated?: boolean; username?: string; role?: string; onboarding?: boolean }>(
      "/api/login",
      { method: "POST", body: JSON.stringify(payload) },
    );
    return { ok: true, username: body.username, role: body.role, onboarding: body.onboarding };
  } catch (e) {
    if (e instanceof ApiError) {
      return { ok: false, error: e.message, totpRequired: !!e.totpRequired };
    }
    return { ok: false, error: (e as Error).message || "login failed" };
  }
}

export async function getMesh(setAuth?: AuthSetter): Promise<MeshResponse> {
  const { body } = await request<MeshResponse>("/api/mesh", {}, setAuth);
  return body;
}

export async function saveMeshConfig(
  body: MeshConfigUpdate,
  setAuth?: AuthSetter,
): Promise<{ config: MeshConfigSummary }> {
  const resp = await request<{ config: MeshConfigSummary }>(
    "/api/mesh/config",
    { method: "PUT", body: JSON.stringify(body) },
    setAuth,
  );
  return resp.body;
}

export async function scanSSHFingerprint(target: string, setAuth?: AuthSetter): Promise<SSHFingerprintResponse> {
  const { body } = await request<SSHFingerprintResponse>(
    "/api/nodes/ssh-fingerprint",
    { method: "POST", body: JSON.stringify({ target }) },
    setAuth,
  );
  return body;
}

export async function addNode(body: AddNodePayload, setAuth?: AuthSetter): Promise<{ nodes: ManagedNode[] }> {
  const resp = await request<{ nodes: ManagedNode[] }>(
    "/api/nodes",
    { method: "POST", body: JSON.stringify(body) },
    setAuth,
  );
  return resp.body;
}

export async function refreshNode(id: string, setAuth?: AuthSetter): Promise<{ nodes: ManagedNode[] }> {
  const resp = await request<{ nodes: ManagedNode[] }>(
    `/api/nodes/${encodeURIComponent(id)}/refresh`,
    { method: "POST", body: "{}" },
    setAuth,
  );
  return resp.body;
}

export async function setupTOTP(setAuth?: AuthSetter): Promise<TOTPSetupResponse> {
  const { body } = await request<TOTPSetupResponse>("/api/me/totp/setup", { method: "POST", body: "{}" }, setAuth);
  return body;
}

export async function enableTOTP(code: string, setAuth?: AuthSetter): Promise<{ enabled: boolean }> {
  const { body } = await request<{ enabled: boolean }>(
    "/api/me/totp/enable",
    { method: "POST", body: JSON.stringify({ code }) },
    setAuth,
  );
  return body;
}

export async function disableTOTP(
  password: string,
  code: string,
  setAuth?: AuthSetter,
): Promise<{ enabled: boolean }> {
  const { body } = await request<{ enabled: boolean }>(
    "/api/me/totp/disable",
    { method: "POST", body: JSON.stringify({ password, code }) },
    setAuth,
  );
  return body;
}

export async function createToken(
  name: string,
  role: string,
  expiresAt?: string,
  nodes?: string[],
  setAuth?: AuthSetter,
): Promise<{ token?: string; name: string; role: string; nodes?: string[] }> {
  const payload: { name: string; role: string; expiresAt?: string; nodes?: string[] } = { name, role };
  if (expiresAt) payload.expiresAt = expiresAt;
  if (nodes && nodes.length > 0) payload.nodes = nodes;
  const { body } = await request<{ token?: string; name: string; role: string; nodes?: string[] }>(
    "/api/tokens",
    { method: "POST", body: JSON.stringify(payload) },
    setAuth,
  );
  return body;
}

export function useApi() {
  const { setAuth } = useApiContext();
  return useCallback(<T,>(path: string, opts?: RequestInit) => request<T>(path, opts, setAuth), [setAuth]);
}

export type UnitsState = {
  units: Unit[];
  scopeErrors: Record<string, string>;
  error: string;
  loading: boolean;
  reload: () => Promise<void>;
};

export const UnitsContext = React.createContext<UnitsState | null>(null);

export function useUnitsPoller(poll = true): UnitsState {
  const api = useApi();
  const [units, setUnits] = useState<Unit[]>([]);
  const [scopeErrors, setScopeErrors] = useState<Record<string, string>>({});
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(true);
  const load = useCallback(async () => {
    try {
      const { body } = await api<{ units?: Unit[]; scopeErrors?: Record<string, string> }>("/api/units");
      setUnits(body.units || []);
      setScopeErrors(body.scopeErrors || {});
      setError("");
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setLoading(false);
    }
  }, [api]);
  useEffect(() => {
    void load();
    if (!poll) return;
    const id = window.setInterval(() => {
      if (!document.hidden) void load();
    }, 5000);
    return () => window.clearInterval(id);
  }, [load, poll]);
  return { units, scopeErrors, error, loading, reload: load };
}

export function useUnits(): UnitsState {
  const ctx = React.useContext(UnitsContext);
  if (!ctx) throw new Error("missing units context");
  return ctx;
}

export type ResourcesState = {
  resources: Resource[];
  scopeErrors: Record<string, string>;
  error: string;
  loading: boolean;
  reload: () => Promise<void>;
};

export const ResourcesContext = React.createContext<ResourcesState | null>(null);

export function useResourcesPoller(poll = true): ResourcesState {
  const api = useApi();
  const [resources, setResources] = useState<Resource[]>([]);
  const [scopeErrors, setScopeErrors] = useState<Record<string, string>>({});
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(true);
  const load = useCallback(async () => {
    try {
      const { body } = await api<{ resources?: Resource[]; scopeErrors?: Record<string, string> }>("/api/resources");
      setResources(body.resources || []);
      setScopeErrors(body.scopeErrors || {});
      setError("");
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setLoading(false);
    }
  }, [api]);
  useEffect(() => {
    void load();
    if (!poll) return;
    const id = window.setInterval(() => {
      if (!document.hidden) void load();
    }, 8000);
    return () => window.clearInterval(id);
  }, [load, poll]);
  return { resources, scopeErrors, error, loading, reload: load };
}

export function useResources(): ResourcesState {
  const ctx = React.useContext(ResourcesContext);
  if (!ctx) throw new Error("missing resources context");
  return ctx;
}

export function useDirtyGuard(dirty: boolean, message = "Discard unsaved changes?") {
  useEffect(() => {
    if (!dirty) return;
    const beforeUnload = (ev: BeforeUnloadEvent) => {
      ev.preventDefault();
      ev.returnValue = message;
    };
    const click = (ev: MouseEvent) => {
      const target = ev.target as Element | null;
      const link = target?.closest?.("a[href]") as HTMLAnchorElement | null;
      if (!link || link.target || link.download || ev.defaultPrevented) return;
      if (link.origin === window.location.origin && !window.confirm(message)) {
        ev.preventDefault();
        ev.stopPropagation();
      }
    };
    window.addEventListener("beforeunload", beforeUnload);
    document.addEventListener("click", click, true);
    return () => {
      window.removeEventListener("beforeunload", beforeUnload);
      document.removeEventListener("click", click, true);
    };
  }, [dirty, message]);
}

// A stable color per node id (hashed to a hue) so the same node reads the same
// color everywhere — the Fleet swatch and each unit row's node chip.
function hslToHex(h: number, s: number, l: number) {
  s /= 100;
  l /= 100;
  const a = s * Math.min(l, 1 - l);
  const f = (n: number) => {
    const k = (n + h / 30) % 12;
    return l - a * Math.max(-1, Math.min(k - 3, Math.min(9 - k, 1)));
  };
  const hex = (x: number) => Math.round(255 * x).toString(16).padStart(2, "0");
  return `#${hex(f(0))}${hex(f(8))}${hex(f(4))}`;
}

// Hex (for <input type=color> compatibility) so a custom override and the auto
// color share the same format.
export function nodeColor(id: string) {
  let h = 0;
  for (let i = 0; i < id.length; i++) h = (h * 31 + id.charCodeAt(i)) >>> 0;
  return hslToHex(h % 360, 62, 58);
}

// Custom per-node colors (from the Fleet edit dialog) override the auto hash.
// Shell provides the map so every unit/resource row's node chip matches the
// Fleet swatch. Falls back to the hash for nodes without a valid hex override.
export const NodeColorContext = React.createContext<Record<string, string>>({});

export function useNodeColor() {
  const overrides = React.useContext(NodeColorContext);
  return useCallback((id: string) => sanitizeHexColor(overrides[id], nodeColor(id)), [overrides]);
}

// Global node selection ("" = all nodes), set from the topbar picker or a
// Fleet row's manage button. Every list view and node-scoped action filters
// by it; Shell provides it alongside the color map.
export const NodeSelContext = React.createContext<{ sel: string; setSel: (id: string) => void; nodes: ManagedNode[] }>({
  sel: "",
  setSel: () => undefined,
  nodes: [],
});

export function useNodeSel() {
  return React.useContext(NodeSelContext);
}

// onNode: does a row tagged with rowNode belong to the selected node?
// Untagged rows are local.
export function onNode(sel: string, rowNode?: string) {
  return !sel || (rowNode || "local") === sel;
}

// gpuOnNode: local GPUs carry no host tag; remote/agent GPUs are tagged with
// their node id (or hostname). No node = show everything.
export function gpuOnNode(d: GPUDevice, node?: ManagedNode) {
  if (!node) return true;
  const hn = node.metrics?.hostname;
  return node.local
    ? !d.host || d.host === "local" || d.host === hn
    : !!d.host && (d.host === node.id || d.host === hn);
}
