import { encode, QrCodeGenerateResult } from "uqr";

export type QRRect = {
  x: number;
  y: number;
  width: number;
  height: number;
};

export type QRMatrix = {
  size: number;
  version: number;
  data: boolean[][];
  rects: QRRect[];
};

export const QR_ECC_LEVEL = "M" as const;
export const QR_QUIET_ZONE = 2;

export function buildPairingURI(origin: string, token: string, name: string, role: string): string {
  return `rookery://pair?url=${encodeURIComponent(origin)}&token=${encodeURIComponent(token)}&name=${encodeURIComponent(name)}&role=${encodeURIComponent(role)}`;
}

export function encodeQRMatrix(text: string): QRMatrix {
  const result: QrCodeGenerateResult = encode(text, {
    ecc: QR_ECC_LEVEL,
    border: QR_QUIET_ZONE,
  });
  const rects: QRRect[] = [];
  for (let y = 0; y < result.size; y++) {
    const row = result.data[y];
    let x = 0;
    while (x < result.size) {
      if (!row[x]) {
        x += 1;
        continue;
      }
      const start = x;
      while (x < result.size && row[x]) {
        x += 1;
      }
      rects.push({ x: start, y, width: x - start, height: 1 });
    }
  }
  return {
    size: result.size,
    version: result.version,
    data: result.data,
    rects,
  };
}

export function renderQRSvg(text: string): string {
  const { size, rects } = encodeQRMatrix(text);
  const modules = rects
    .map((r) => `<rect x="${r.x}" y="${r.y}" width="${r.width}" height="${r.height}" fill="#000000"/>`)
    .join("");
  return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 ${size} ${size}" shape-rendering="crispEdges"><rect width="${size}" height="${size}" fill="#ffffff"/>${modules}</svg>`;
}
