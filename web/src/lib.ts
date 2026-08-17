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

export interface ManagedNode {
  id: string;
  address?: string;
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

export function lineDiff(before: string, after: string): Array<[string, string]> {
  const a = before.split("\n");
  const b = after.split("\n");
  const dp = Array.from({ length: a.length + 1 }, () => new Array<number>(b.length + 1).fill(0));
  for (let i = a.length - 1; i >= 0; i--) {
    for (let j = b.length - 1; j >= 0; j--) {
      dp[i][j] = a[i] === b[j] ? dp[i + 1][j + 1] + 1 : Math.max(dp[i + 1][j], dp[i][j + 1]);
    }
  }
  const out: Array<[string, string]> = [];
  let i = 0;
  let j = 0;
  while (i < a.length && j < b.length) {
    if (a[i] === b[j]) {
      out.push([" ", a[i]]);
      i++;
      j++;
    } else if (dp[i + 1][j] >= dp[i][j + 1]) {
      out.push(["-", a[i]]);
      i++;
    } else {
      out.push(["+", b[j]]);
      j++;
    }
  }
  while (i < a.length) {
    out.push(["-", a[i]]);
    i++;
  }
  while (j < b.length) {
    out.push(["+", b[j]]);
    j++;
  }
  return out;
}

export function insertIntoSection(text: string, section: string, lines: string[]): string {
  const marker = `[${section}]`;
  const idx = text.indexOf(marker);
  if (idx < 0) return `${text.trimEnd()}\n\n${marker}\n${lines.join("\n")}\n`;
  const nl = text.indexOf("\n", idx + marker.length);
  const pos = nl < 0 ? text.length : nl + 1;
  return text.slice(0, pos) + lines.join("\n") + "\n" + text.slice(pos);
}
