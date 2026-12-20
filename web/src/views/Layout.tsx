import { useQueryClient } from "@tanstack/react-query";
import {
  Link,
  Outlet,
  useNavigate,
  useRouterState,
} from "@tanstack/react-router";
import {
  BookOpen,
  Clock,
  Flag,
  Layers,
  LogOut,
  type LucideIcon,
  Moon,
  Server,
  Settings,
  Sun,
} from "lucide-react";

import { $api } from "../api/client";
import { useLiveState } from "../live";
import logo from "../logo.svg";
import { type Section, sectionOf, sections } from "../sections";
import { useTheme } from "../theme";
import { CommandBar } from "./CommandBar";
import { Notices } from "./Notices";
import { Tree } from "./Tree";

const icons: Record<Section["label"], LucideIcon> = {
  Flags: Flag,
  Infrastructure: Server,
  Layers: Layers,
  Records: BookOpen,
  History: Clock,
  Lanvoy: Settings,
};

/** A person's initials, for their avatar: "Grace Example" is GE. */
function initials(name: string): string {
  return name
    .split(/\s+/)
    .filter(Boolean)
    .slice(0, 2)
    .map((w) => w.charAt(0).toUpperCase())
    .join("");
}

/**
 * The frame around every page after signing in: the top bar, the rail of
 * sections, the infrastructure tree, and the page with its section's tabs.
 */
export function Layout() {
  useLiveState();
  const path = useRouterState({ select: (s) => s.location.pathname });
  const section = sectionOf(path);
  const navigate = useNavigate();
  const client = useQueryClient();
  const [theme, toggleTheme] = useTheme();
  const session = $api.useQuery("get", "/session");
  const flags = $api.useQuery("get", "/flags", undefined, {
    enabled: session.isSuccess,
  });
  const signOut = $api.useMutation("delete", "/session", {
    onSuccess: async () => {
      client.clear();
      await navigate({ to: "/sign-in" });
    },
  });
  // The counts are of new flags: acknowledged ones wait apart.
  const fresh = flags.data?.filter((f) => !f.acknowledgment) ?? [];
  const actNow = fresh.filter((f) => f.level === "act now").length;
  const attention = fresh.filter((f) => f.level === "attention").length;
  const tabs = section && section.pages.length > 1 ? section.pages : [];
  const onTab = tabs.some((p) => p.to === path);

  return (
    <div className="app">
      <header className="top">
        <Link to="/" className="logo">
          <img className="mark" src={logo} alt="" width={22} height={22} />
          Lanvoy
        </Link>
        {import.meta.env.MODE === "demo" && (
          <span
            className="pill sample"
            title="The browser answers the API from sample data: nothing here is real."
          >
            Sample data
          </span>
        )}
        <div className="counts">
          {actNow > 0 && (
            <Link to="/flags" search={{ level: "now" }} className="pill now">
              {actNow} act now
            </Link>
          )}
          {attention > 0 && (
            <Link
              to="/flags"
              search={{ level: "attention" }}
              className="pill attn"
            >
              {attention} attention
            </Link>
          )}
        </div>
        {session.data && <CommandBar />}
        <div className="right">
          <button
            type="button"
            className="iconbtn"
            aria-label={
              theme === "dark" ? "Use the light theme" : "Use the dark theme"
            }
            title={
              theme === "dark" ? "Use the light theme" : "Use the dark theme"
            }
            onClick={toggleTheme}
          >
            {theme === "dark" ? <Sun size={16} /> : <Moon size={16} />}
          </button>
          {session.data && (
            <details className="menu">
              <summary>
                <span className="who">{session.data.name}</span>
                <span className="avatar" aria-hidden="true">
                  {initials(session.data.name)}
                </span>
              </summary>
              <div className="menu-body">
                <p>
                  {session.data.name}, {session.data.role}
                </p>
                <button
                  type="button"
                  onClick={() => {
                    signOut.mutate({});
                  }}
                >
                  <LogOut size={14} aria-hidden="true" />
                  Sign out
                </button>
              </div>
            </details>
          )}
        </div>
      </header>
      <nav className="rail" aria-label="Sections">
        {sections.map((s) => {
          const Icon = icons[s.label];
          return (
            <Link
              key={s.label}
              to={s.pages[0].to}
              aria-label={s.label}
              title={s.label}
              aria-current={s === section ? "true" : undefined}
              className={s === section ? "here" : undefined}
            >
              <Icon size={18} aria-hidden="true" />
            </Link>
          );
        })}
      </nav>
      <Tree />
      <main className="main">
        {onTab && section && (
          <nav className="tabs" aria-label={section.label}>
            {tabs.map((p) => (
              <Link
                key={p.to}
                to={p.to}
                aria-current={p.to === path ? "page" : undefined}
                className={p.to === path ? "here" : undefined}
              >
                {p.label}
              </Link>
            ))}
          </nav>
        )}
        <div className="page">
          {session.data && <Notices notices={session.data.notices} />}
          <Outlet />
        </div>
      </main>
    </div>
  );
}
