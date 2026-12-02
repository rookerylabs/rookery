export type UnitState = "failed" | "running" | "pending" | "stopped" | "unknown";

export interface AuthState {
  required: boolean;
  authenticated: boolean;
  readOnly: boolean;
  setupNeeded: boolean;
  onboarding: boolean;
  username: string;
  email: string;
  role: string;
  oidc: { enabled?: boolean; name?: string } | null;
  passwordLogin: boolean;
  totpEnabled?: boolean;
  nodes?: string[];
}

export type AuthStatus = AuthState;

export interface APIToken {
  name: string;
  role: string;
  nodes?: string[];
  expiresAt?: string;
  lastUsedAt?: string;
  createdAt?: string;
}

export interface Unit {
  scope: string;
  scopeKind?: "rootful" | "rootless";
  scopeUser?: string;
  node?: string;
  name: string;
  kind: string;
  description?: string;
  image?: string;
  subdir?: string;
  autoUpdate?: string;
  active?: string;
  sub?: string;
  load?: string;
  result?: string;
  exitCode?: number;
  restarts?: number;
  pod?: string;
  gpus?: string[];
  stats?: { cpuPct?: number; memBytes?: number };
  health?: string;
  service?: string;
  path?: string;
  unitFile?: string;
  readOnly?: boolean;
}

// Resource is a live podman network or volume (from /api/resources), tagged
// whether a Quadlet unit manages it.
export interface Resource {
  kind: string; // "network" | "volume"
  name: string;
  scope: string;
  node?: string;
  driver?: string;
  detail?: string;
  managed: boolean;
  used?: boolean; // referenced by a container/unit; drives the row icon color
}

export interface HostInfo {
  metrics?: {
    hostname?: string;
    kernel?: string;
    cpuPct?: number;
    load1?: number;
    cores?: number;
    memTotalKb?: number;
    memAvailKb?: number;
    diskTotalBytes?: number;
    diskAvailBytes?: number;
    netRxBytesSec?: number;
    netTxBytesSec?: number;
  };
  podman?: { version?: string };
  selinuxEnforcing?: boolean;
  generatorAvailable?: boolean;
  scopes?: string[];
}

export interface LicenseStatus {
  edition: string;
  plan: string;
  managedNodes: number;
  nodeLimit: number;
  nodesRemaining: number;
  nodesOverLimit: number;
  localUserLimit: number;
  ssoUserLimit: number;
  nodes: string[];
  enterpriseAvailable: boolean;
  enforcement: string;
  message: string;
}

export interface MeshStatus {
  provider: string;
  connected: boolean;
  selfIp?: string;
  selfName?: string;
  controlUrl?: string;
  networkId?: string;
  peers: number;
}

export interface MeshProviderStatus {
  provider: string;
  source: string;
  connected: boolean;
  selfIp?: string;
  selfName?: string;
  controlUrl?: string;
  networkId?: string;
  peerCount: number;
  error?: string;
}

export interface MeshPeer {
  id: string;
  name: string;
  hostname?: string;
  dnsName?: string;
  ip: string;
  ips?: string[];
  provider: string;
  source: string;
  os?: string;
  online: boolean;
  lastSeen?: string;
  tags?: string[];
  self?: boolean;
  managed?: boolean;
  managedNodeId?: string;
}

export interface MeshProviderConfigSummary {
  url: string;
  configured: boolean;
  hasApiKey: boolean;
  locked: boolean;
  networkId?: string;
}

export interface MeshConfigSummary {
  headscale: MeshProviderConfigSummary;
  netbird: MeshProviderConfigSummary;
  zerotier: MeshProviderConfigSummary;
}

export interface MeshResponse {
  providers: MeshProviderStatus[];
  peers: MeshPeer[];
  config: MeshConfigSummary;
}

export interface MeshConfigUpdate {
  headscale?: { url: string; apiKey?: string; clearApiKey?: boolean };
  netbird?: { url: string; apiKey?: string; clearApiKey?: boolean };
  zerotier?: { url: string; networkId: string; apiKey?: string; clearApiKey?: boolean };
}

export interface SSHFingerprint {
  keyType: string;
  fingerprint: string;
  keyLine: string;
}

export interface SSHFingerprintResponse {
  host: string;
  fingerprints: SSHFingerprint[];
}

export interface AddNodePayload {
  kind?: "ssh" | "agent";
  id: string;
  target?: string;
  url?: string;
  token?: string;
  caPem?: string;
  acceptHostKey?: string;
}

export interface TOTPSetupResponse {
  secret: string;
  otpauthUri: string;
}

export interface ManagedNode {
  id: string;
  kind?: "local" | "ssh" | "agent";
  address?: string;
  agentUrl?: string;
  agentVersion?: string;
  lastSeen?: string;
  runtime?: boolean;
  mesh?: MeshStatus[];
  local: boolean;
  scopes: Array<{ label: string; user?: string; system: boolean; kind?: "rootful" | "rootless" }>;
  labels?: string[];
  unitDirs: string[];
  units: number;
  running: number;
  failed: number;
  unknown: number;
  rootful?: NodeCounts;
  rootless?: NodeCounts;
  metrics?: HostInfo["metrics"];
  errors?: string[];
  color?: string;
  displayName?: string;
}

export type NodeInventory = ManagedNode;

export interface NodeCounts {
  units: number;
  running: number;
  failed: number;
  unknown: number;
}

export interface NodeGroup {
  label: string;
  nodes: string[];
  units: number;
  running: number;
  failed: number;
  unknown: number;
}

export interface PolicyFinding {
  key: string;
  policy: string;
  severity: string;
  node: string;
  scope: string;
  unit?: string;
  message: string;
  waived?: boolean;
  waiverReason?: string;
  waivedBy?: string;
}

export interface AuditEvent {
  id: number;
  actor: string;
  action: string;
  target: string;
  detail?: unknown;
  createdAt?: string;
}

export interface ValidationIssue {
  line?: number;
  col?: number;
  message: string;
}

export interface ValidationResult {
  available?: boolean;
  valid?: boolean;
  output?: string;
  stage?: string;
  generator?: string;
  issues?: ValidationIssue[];
}

export interface UpdateInfo {
  node?: string;
  scope: string;
  name: string;
  image?: string;
  updateAvailable?: boolean;
  note?: string;
}

export interface GPUDevice {
  host?: string;
  vendor: string;
  name: string;
  utilizationPct: number;
  memoryUsedMb: number;
  memoryTotalMb: number;
}

export function stateClass(unit: Unit): UnitState {
  if (unit.active === "failed") return "failed";
  if (unit.active === "active") return "running";
  if (unit.active === "activating" || unit.active === "deactivating") return "pending";
  if (unit.load === "unknown") return "unknown";
  return "stopped";
}

export function stateLabel(unit: Unit): string {
  if (unit.load === "unknown") return "unknown";
  let label = unit.sub && unit.sub !== unit.active ? `${unit.active} (${unit.sub})` : unit.active || "unknown";
  if (unit.result === "exit-code") label += ` · exit ${unit.exitCode ?? "?"}`;
  return label;
}

export function fmtBytes(n: number): string {
  if (n < 1048576) return `${Math.max(1, Math.round(n / 1024))} KB`;
  if (n < 1073741824) return `${Math.round(n / 1048576)} MB`;
  return `${(n / 1073741824).toFixed(1)} GB`;
}

export function diskPct(m: HostInfo["metrics"]): number | null {
  if (!m || m.diskTotalBytes == null || m.diskTotalBytes <= 0) return null;
  const avail = m.diskAvailBytes ?? 0;
  const pct = Math.round(100 * (1 - avail / m.diskTotalBytes));
  return Math.max(0, Math.min(100, pct));
}

export function fmtRate(bytesPerSec: number): string {
  if (bytesPerSec < 1024) return `${Math.round(bytesPerSec)} B/s`;
  if (bytesPerSec < 1048576) return `${Math.max(1, Math.round(bytesPerSec / 1024))} KB/s`;
  return `${(bytesPerSec / 1048576).toFixed(1)} MB/s`;
}

const MAX_DIFF_CELLS = 2_000_000;

export function lineDiff(before: string, after: string): Array<[string, string]> {
  const a = before.split("\n");
  const b = after.split("\n");

  let start = 0;
  while (start < a.length && start < b.length && a[start] === b[start]) {
    start++;
  }
  let endA = a.length;
  let endB = b.length;
  while (endA > start && endB > start && a[endA - 1] === b[endB - 1]) {
    endA--;
    endB--;
  }

  const out: Array<[string, string]> = [];
  for (let k = 0; k < start; k++) {
    out.push([" ", a[k]]);
  }

  const midA = endA - start;
  const midB = endB - start;

  if (midA * midB > MAX_DIFF_CELLS) {
    // Linear-memory fallback so huge files never OOM the browser tab.
    let i = start;
    let j = start;
    const lookahead = 64;
    while (i < endA && j < endB) {
      if (a[i] === b[j]) {
        out.push([" ", a[i]]);
        i++;
        j++;
        continue;
      }
      let matchI = -1;
      for (let d = 1; d <= lookahead && i + d < endA; d++) {
        if (a[i + d] === b[j]) {
          matchI = i + d;
          break;
        }
      }
      let matchJ = -1;
      for (let d = 1; d <= lookahead && j + d < endB; d++) {
        if (a[i] === b[j + d]) {
          matchJ = j + d;
          break;
        }
      }
      if (matchI !== -1 && (matchJ === -1 || matchI - i <= matchJ - j)) {
        while (i < matchI) out.push(["-", a[i++]]);
      } else if (matchJ !== -1) {
        while (j < matchJ) out.push(["+", b[j++]]);
      } else {
        out.push(["-", a[i++]]);
        out.push(["+", b[j++]]);
      }
    }
    while (i < endA) out.push(["-", a[i++]]);
    while (j < endB) out.push(["+", b[j++]]);
  } else if (midA > 0 || midB > 0) {
    const dp = Array.from({ length: midA + 1 }, () => new Uint32Array(midB + 1));
    for (let i = midA - 1; i >= 0; i--) {
      for (let j = midB - 1; j >= 0; j--) {
        dp[i][j] = a[start + i] === b[start + j] ? dp[i + 1][j + 1] + 1 : Math.max(dp[i + 1][j], dp[i][j + 1]);
      }
    }
    let i = 0;
    let j = 0;
    while (i < midA && j < midB) {
      if (a[start + i] === b[start + j]) {
        out.push([" ", a[start + i]]);
        i++;
        j++;
      } else if (dp[i + 1][j] >= dp[i][j + 1]) {
        out.push(["-", a[start + i]]);
        i++;
      } else {
        out.push(["+", b[start + j]]);
        j++;
      }
    }
    while (i < midA) {
      out.push(["-", a[start + i]]);
      i++;
    }
    while (j < midB) {
      out.push(["+", b[start + j]]);
      j++;
    }
  }

  for (let k = endA; k < a.length; k++) {
    out.push([" ", a[k]]);
  }
  return out;
}

export const HEX_COLOR_RE = /^#[0-9a-fA-F]{6}$/;

export function sanitizeHexColor(color: string | undefined | null, fallback: string): string {
  return color && HEX_COLOR_RE.test(color) ? color : fallback;
}

export function escapeCsvCell(value: string): string {
  const safe = /^[=+\-@\t\r]/.test(value) ? `'${value}` : value;
  return `"${safe.replace(/"/g, '""')}"`;
}

export function insertIntoSection(text: string, section: string, lines: string[]): string {
  const marker = `[${section}]`;
  const idx = text.indexOf(marker);
  if (idx < 0) return `${text.trimEnd()}\n\n${marker}\n${lines.join("\n")}\n`;
  const nl = text.indexOf("\n", idx + marker.length);
  const pos = nl < 0 ? text.length : nl + 1;
  return text.slice(0, pos) + lines.join("\n") + "\n" + text.slice(pos);
}

export function sanitizeNodeId(raw: string): string {
  const cleaned = raw
    .trim()
    .replace(/[^A-Za-z0-9._-]+/g, "-")
    .replace(/^[^A-Za-z0-9]+/, "")
    .replace(/-+$/, "");
  return cleaned.slice(0, 64);
}

export function formatAgentUrlFromIP(ip: string, port = 7666): string {
  const trimmed = ip.trim();
  if (!trimmed) return "";
  const host = trimmed.includes(":") && !trimmed.startsWith("[") ? `[${trimmed}]` : trimmed;
  return `https://${host}:${port}`;
}

export function parseNodeList(raw: string): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const part of raw.split(",")) {
    const id = part.trim();
    if (!id || seen.has(id)) continue;
    seen.add(id);
    out.push(id);
  }
  return out;
}

export function signatureStatusMeta(status?: string): { label: string; tone: "ok" | "warn" } | null {
  if (!status) return null;
  switch (status) {
    case "verified":
      return { label: "Signature verified", tone: "ok" };
    case "unsigned":
      return { label: "Unsigned archive", tone: "warn" };
    case "different_instance":
      return { label: "Signed by another instance", tone: "warn" };
    default:
      return { label: `Signature ${status.replace(/_/g, " ")}`, tone: "warn" };
  }
}
