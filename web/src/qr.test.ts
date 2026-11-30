import { describe, expect, it } from "vitest";
import { buildPairingURI, encodeQRMatrix, QR_QUIET_ZONE, renderQRSvg } from "./qr";

describe("qr pairing", () => {
  it("builds an encoded rookery://pair URI", () => {
    const uri = buildPairingURI(
      "https://podman.example.com:7665",
      "rk_tok+abc/def=123",
      "phone & tablet",
      "admin",
    );
    expect(uri).toBe(
      "rookery://pair?url=https%3A%2F%2Fpodman.example.com%3A7665&token=rk_tok%2Babc%2Fdef%3D123&name=phone%20%26%20tablet&role=admin",
    );

    const parsed = new URL(uri);
    expect(parsed.protocol).toBe("rookery:");
    expect(parsed.host).toBe("pair");
    expect(parsed.searchParams.get("url")).toBe("https://podman.example.com:7665");
    expect(parsed.searchParams.get("token")).toBe("rk_tok+abc/def=123");
    expect(parsed.searchParams.get("name")).toBe("phone & tablet");
    expect(parsed.searchParams.get("role")).toBe("admin");
  });

  it("encodes a square QR matrix with a 2-module white quiet zone", () => {
    const uri = buildPairingURI("https://host.local", "secret-token-value", "ios-app", "viewer");
    const matrix = encodeQRMatrix(uri);

    expect(matrix.size).toBeGreaterThanOrEqual(21 + QR_QUIET_ZONE * 2);
    expect(matrix.data.length).toBe(matrix.size);
    expect(matrix.data.every((row) => row.length === matrix.size)).toBe(true);
    expect(matrix.rects.length).toBeGreaterThan(0);

    // Top, bottom, left, and right quiet-zone borders must all be light (false).
    for (let b = 0; b < QR_QUIET_ZONE; b++) {
      for (let i = 0; i < matrix.size; i++) {
        expect(matrix.data[b][i]).toBe(false);
        expect(matrix.data[matrix.size - 1 - b][i]).toBe(false);
        expect(matrix.data[i][b]).toBe(false);
        expect(matrix.data[i][matrix.size - 1 - b]).toBe(false);
      }
    }

    // Finder pattern top-left corner right inside the quiet zone must be dark (true).
    expect(matrix.data[QR_QUIET_ZONE][QR_QUIET_ZONE]).toBe(true);

    // Every dark cell must be covered by rects and no light cell may be covered.
    let darkCells = 0;
    for (const row of matrix.data) {
      for (const cell of row) {
        if (cell) darkCells += 1;
      }
    }
    const rectArea = matrix.rects.reduce((sum, r) => sum + r.width * r.height, 0);
    expect(rectArea).toBe(darkCells);
  });

  it("renders a crisp white-background SVG with black module rects", () => {
    const uri = buildPairingURI("http://127.0.0.1:7665", "tok123", "cli", "viewer");
    const svg = renderQRSvg(uri);
    const { size } = encodeQRMatrix(uri);

    expect(svg).toContain(`viewBox="0 0 ${size} ${size}"`);
    expect(svg).toContain(`<rect width="${size}" height="${size}" fill="#ffffff"/>`);
    expect(svg).toContain('fill="#000000"/>');
    expect(svg.startsWith("<svg ")).toBe(true);
    expect(svg.endsWith("</svg>")).toBe(true);
  });
});
