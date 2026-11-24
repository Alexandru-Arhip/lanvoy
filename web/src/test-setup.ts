import { cleanup } from "@testing-library/react";
import { afterEach } from "vitest";

// Each test starts from an empty page; Vitest does not do this on its own
// because its globals are off.
afterEach(cleanup);
