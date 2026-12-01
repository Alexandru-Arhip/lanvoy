import { useQueryClient } from "@tanstack/react-query";
import { Link, Outlet, useNavigate } from "@tanstack/react-router";

import { $api } from "../api/client";
import { useLiveState } from "../live";
import { Flags } from "./Flags";
import { Notices } from "./Notices";

export function Layout() {
  useLiveState();
  const navigate = useNavigate();
  const client = useQueryClient();
  const session = $api.useQuery("get", "/session");
  const signOut = $api.useMutation("delete", "/session", {
    onSuccess: async () => {
      client.clear();
      await navigate({ to: "/sign-in" });
    },
  });

  return (
    <>
      <header>
        <nav>
          <strong>Lanvoy</strong>
          <Link to="/">Machines</Link>
          <Link to="/clusters">Clusters</Link>
          <Link to="/connect">Connect a machine</Link>
          <Link to="/connect-interface">Connect a management interface</Link>
          <Link to="/emergency-keys">Emergency keys</Link>
          <Link to="/certificate">Certificate</Link>
          <Link to="/backups">Backups</Link>
          <Link to="/updates">Updates</Link>
          <Link to="/plan">Address plan</Link>
          <Link to="/catalog">Catalog</Link>
          <Link to="/inventory">Inventory</Link>
          <Link to="/places">Places</Link>
          <Link to="/machine-updates">Machine updates</Link>
          <Link to="/packages">Packages</Link>
          <Link to="/settings">Time servers, console and DNS servers</Link>
          <Link to="/local-users">Local users</Link>
          <Link to="/people">People</Link>
          <Link to="/profile">Your SSH keys</Link>
          <Link to="/history">History</Link>
        </nav>
        {session.data && (
          <span>
            {session.data.name}, {session.data.role}{" "}
            <button
              type="button"
              onClick={() => {
                signOut.mutate({});
              }}
            >
              Sign out
            </button>
          </span>
        )}
      </header>
      <main>
        {session.data && <Flags />}
        {session.data && <Notices notices={session.data.notices} />}
        <Outlet />
      </main>
    </>
  );
}
