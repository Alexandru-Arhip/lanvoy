import { useQueryClient } from "@tanstack/react-query";

import { $api, type Schemas } from "../api/client";
import { when } from "../format";

/** The recoveries at the Lanvoy machine's console the person is yet to be shown. */
export function Notices({ notices }: { notices: Schemas["Notice"][] }) {
  const client = useQueryClient();
  const dismiss = $api.useMutation("delete", "/session/notices/{notice}", {
    onSuccess: () =>
      client.invalidateQueries({ queryKey: ["get", "/session"] }),
  });
  if (notices.length === 0) {
    return null;
  }
  return (
    <section role="status" aria-label="Notices">
      {notices.map((n) => (
        <p key={n.id}>
          Access was recovered at the Lanvoy machine&apos;s console with the
          recovery key, on {when(n.at)}:{" "}
          {n.kind === "restored"
            ? `${n.person.name}'s access was restored.`
            : `${n.person.name} was created as a new admin.`}{" "}
          <button
            type="button"
            onClick={() => {
              dismiss.mutate({ params: { path: { notice: n.id } } });
            }}
          >
            Dismiss
          </button>
        </p>
      ))}
    </section>
  );
}
