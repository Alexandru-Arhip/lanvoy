import { useNavigate } from "@tanstack/react-router";

import { $api, message } from "../api/client";

/**
 * Removing a machine Lanvoy knows without an operating system, outside
 * clusters, from Lanvoy, which stops managing it while it still exists:
 * an access change.
 */
export function MachineRemoval({
  machine,
  viaInterface,
}: {
  machine: number;
  viaInterface: boolean;
}) {
  const navigate = useNavigate();
  const remove = $api.useMutation("post", "/machines/{machine}/remove", {
    onSuccess: (p: { change: number }) =>
      navigate({ to: "/changes/$change", params: { change: p.change } }),
  });

  return (
    <section data-testid="removal">
      <h2>Removal</h2>
      <p>
        Removing the machine has Lanvoy stop managing it while it still exists.
        The scopes on it go, and the plan takes its addresses back; its history
        stays, and its asset stays in the inventory. Started from a USB stick or
        connected again, it comes back. Removing is an access change, so it
        needs approval.
      </p>
      {viaInterface && (
        <p>
          Lanvoy stops reading its management interface and forgets its
          credentials there, leaving its own account on it.
        </p>
      )}
      <button
        type="button"
        disabled={remove.isPending}
        onClick={() => {
          remove.mutate({ params: { path: { machine } } });
        }}
      >
        Preview removing it from Lanvoy
      </button>
      {remove.isError && <p role="alert">{message(remove.error)}</p>}
    </section>
  );
}
