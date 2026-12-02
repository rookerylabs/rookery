import { describe, expect, it } from "vitest";
import {
  diskPct,
  escapeCsvCell,
  fmtRate,
  formatAgentUrlFromIP,
  insertIntoSection,
  lineDiff,
  parseNodeList,
  sanitizeHexColor,
  sanitizeNodeId,
  signatureStatusMeta,
  stateClass,
  stateLabel,
} from "./lib";

describe("state helpers", () => {
  it("classifies active states", () => {
    expect(stateClass({ scope: "system", name: "a.container", kind: "container", active: "active" })).toBe("running");
    expect(stateClass({ scope: "system", name: "a.container", kind: "container", active: "failed" })).toBe("failed");
    expect(stateClass({ scope: "system", name: "a.container", kind: "container", load: "unknown" })).toBe("unknown");
  });

  it("includes exit codes in labels", () => {
    expect(stateLabel({ scope: "system", name: "a.container", kind: "container", active: "failed", result: "exit-code", exitCode: 2 })).toContain("exit 2");
  });
});

describe("editor helpers", () => {
  it("inserts into existing sections", () => {
    expect(insertIntoSection("[Container]\nImage=x\n", "Container", ["Secret=db"])).toBe("[Container]\nSecret=db\nImage=x\n");
  });

  it("computes added and removed lines", () => {
    expect(lineDiff("a\nb", "a\nc").map(([op]) => op)).toEqual([" ", "-", "+"]);
  });

  it("handles large inputs without OOM using linear-memory fallback", () => {
    const beforeLines = ["header", ...Array.from({ length: 1600 }, (_, i) => `old-${i}`), "footer"];
    const afterLines = ["header", ...Array.from({ length: 1600 }, (_, i) => `new-${i}`), "footer"];
    const diff = lineDiff(beforeLines.join("\n"), afterLines.join("\n"));
    expect(diff[0]).toEqual([" ", "header"]);
    expect(diff[diff.length - 1]).toEqual([" ", "footer"]);
    const reconstructedBefore = diff.filter(([op]) => op !== "+").map(([, line]) => line);
    const reconstructedAfter = diff.filter(([op]) => op !== "-").map(([, line]) => line);
    expect(reconstructedBefore).toEqual(beforeLines);
    expect(reconstructedAfter).toEqual(afterLines);
  });

  it("sanitizes CSV formula cells and quotes embedded quotes", () => {
    expect(escapeCsvCell("normal")).toBe('"normal"');
    expect(escapeCsvCell('say "hi"')).toBe('"say ""hi"""');
    expect(escapeCsvCell("=SUM(A1:A2)")).toBe("\"'=SUM(A1:A2)\"");
    expect(escapeCsvCell("+1+2")).toBe("\"'+1+2\"");
    expect(escapeCsvCell("-cmd")).toBe("\"'-cmd\"");
    expect(escapeCsvCell("@evil")).toBe("\"'@evil\"");
    expect(escapeCsvCell("\t=1")).toBe("\"'\t=1\"");
    expect(escapeCsvCell("\r=1")).toBe("\"'\r=1\"");
  });

  it("validates hex colors strictly", () => {
    expect(sanitizeHexColor("#1a2B3c", "#000000")).toBe("#1a2B3c");
    expect(sanitizeHexColor("red; background-image: url(x)", "#123456")).toBe("#123456");
    expect(sanitizeHexColor("#fff", "#123456")).toBe("#123456");
    expect(sanitizeHexColor("", "#123456")).toBe("#123456");
    expect(sanitizeHexColor(undefined, "#123456")).toBe("#123456");
  });
});

describe("metrics helpers", () => {
  it("formats rates by tier", () => {
    expect(fmtRate(0)).toBe("0 B/s");
    expect(fmtRate(512)).toBe("512 B/s");
    expect(fmtRate(1023)).toBe("1023 B/s");
    expect(fmtRate(1024)).toBe("1 KB/s");
    expect(fmtRate(1536)).toBe("2 KB/s");
    expect(fmtRate(1048575)).toBe("1024 KB/s");
    expect(fmtRate(1048576)).toBe("1.0 MB/s");
    expect(fmtRate(1572864)).toBe("1.5 MB/s");
  });

  it("computes disk percent", () => {
    expect(diskPct({})).toBeNull();
    expect(diskPct({ diskTotalBytes: 0, diskAvailBytes: 0 })).toBeNull();
    expect(diskPct({ diskTotalBytes: 100, diskAvailBytes: 25 })).toBe(75);
    expect(diskPct({ diskTotalBytes: 100, diskAvailBytes: 100 })).toBe(0);
    expect(diskPct({ diskTotalBytes: 100, diskAvailBytes: 0 })).toBe(100);
    expect(diskPct({ diskTotalBytes: 1000, diskAvailBytes: 900 } as any)).toBe(10);
  });
});

describe("four-kind state parity", () => {
  it("maps systemctl triples to state classes for each Quadlet kind", () => {
    const cases: Array<[any, string]> = [
      [{ load: "loaded", active: "active", sub: "running" }, "running"],
      [{ load: "loaded", active: "inactive", sub: "dead" }, "stopped"],
      [{ active: "failed", sub: "failed", result: "exit-code", exitCode: 1 }, "failed"],
      [{ load: "not-found", active: "inactive", sub: "dead" }, "stopped"],
    ];
    for (const [st, want] of cases) {
      expect(stateClass({ scope: "system", name: "x.container", kind: "container", ...st })).toBe(want);
      expect(stateClass({ scope: "system", name: "x.pod", kind: "pod", ...st })).toBe(want);
      expect(stateClass({ scope: "system", name: "x.network", kind: "network", ...st })).toBe(want);
      expect(stateClass({ scope: "system", name: "x.volume", kind: "volume", ...st })).toBe(want);
    }
    // not-found must never be running
    expect(stateClass({ scope: "system", name: "x.volume", kind: "volume", load: "not-found", active: "inactive", sub: "dead" })).not.toBe("running");
  });
});

describe("v0.3.0 fleet and backup helpers", () => {
  it("sanitizes mesh peer names into valid Rookery node IDs", () => {
    expect(sanitizeNodeId("edge-01.tailnet")).toBe("edge-01.tailnet");
    expect(sanitizeNodeId("  ---My NAS Box!  ")).toBe("My-NAS-Box");
    expect(sanitizeNodeId("a".repeat(80)).length).toBe(64);
  });

  it("formats agent URLs for IPv4 and IPv6 mesh addresses", () => {
    expect(formatAgentUrlFromIP("100.64.0.5")).toBe("https://100.64.0.5:7666");
    expect(formatAgentUrlFromIP("fd7a:115c:a1e0::1")).toBe("https://[fd7a:115c:a1e0::1]:7666");
    expect(formatAgentUrlFromIP("")).toBe("");
  });

  it("parses and deduplicates comma-separated node lists", () => {
    expect(parseNodeList(" nas , edge-1, , nas ")).toEqual(["nas", "edge-1"]);
    expect(parseNodeList("")).toEqual([]);
  });

  it("maps backup restore signature statuses to readable labels", () => {
    expect(signatureStatusMeta("verified")).toEqual({ label: "Signature verified", tone: "ok" });
    expect(signatureStatusMeta("unsigned")).toEqual({ label: "Unsigned archive", tone: "warn" });
    expect(signatureStatusMeta("different_instance")).toEqual({ label: "Signed by another instance", tone: "warn" });
    expect(signatureStatusMeta("")).toBeNull();
  });
});
