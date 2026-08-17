import { describe, expect, it } from "vitest";
import { diskPct, fmtRate, insertIntoSection, lineDiff, stateClass, stateLabel } from "./lib";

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
