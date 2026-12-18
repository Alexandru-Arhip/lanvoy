import { describe, expect, test } from "vitest";

import { sizeNamed } from "./format";

describe("a disk's size", () => {
  test("is named by a model giving it in gigabytes or terabytes, not by one giving another or none", () => {
    expect(sizeNamed("PC711 NVMe SK hynix 512GB", 512110190592)).toBe(true);
    expect(sizeNamed("Samsung SSD 870 EVO 1TB", 1000204886016)).toBe(true);
    expect(sizeNamed("Micron 5300 1.92 TB", 1920383410176)).toBe(true);
    expect(sizeNamed("Pretend 2TB", 512110190592)).toBe(false);
    expect(sizeNamed("MZ7L3480", 480103981056)).toBe(false);
    expect(sizeNamed(undefined, 480103981056)).toBe(false);
  });
});
