import { $api } from "../api/client";

/** What someone should act on, at the top of every page. */
export function Flags() {
  const flags = $api.useQuery("get", "/flags");
  if (!flags.data || flags.data.length === 0) {
    return null;
  }
  return (
    <section aria-label="Flags">
      {flags.data.map((f) => (
        <p key={f.subject} role={f.level === "act now" ? "alert" : undefined}>
          <strong>{f.level === "act now" ? "Act now" : "Attention"}:</strong>{" "}
          {f.message}
        </p>
      ))}
    </section>
  );
}
