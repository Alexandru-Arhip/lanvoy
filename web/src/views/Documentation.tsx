import { Link } from "@tanstack/react-router";

import { $api, message } from "../api/client";
import { documentationPageRoute } from "../router";
import { useTheme } from "../theme";

/**
 * The documentation, read in Lanvoy exactly as an export holds it: the index
 * on the left, and the page, generated as it opens, in a frame beside it,
 * which runs no script. Its links leave the frame, so the address follows
 * the page read.
 */
export function Documentation({ page }: { page: string }) {
  const index = $api.useQuery("get", "/documentation");
  const [theme] = useTheme();
  const title =
    index.data?.flatMap((g) => g.pages).find((p) => p.page === page)?.title ??
    page;
  return (
    <div className="documentation">
      <nav aria-label="The documentation's pages">
        {index.isError && <p role="alert">{message(index.error)}</p>}
        {index.data?.map((g) => (
          <section key={g.name} aria-label={g.name}>
            <h2>{g.name}</h2>
            <ul>
              {g.pages.map((p) => (
                <li key={p.page}>
                  <Link to="/documentation/$page" params={{ page: p.page }}>
                    {p.title}
                  </Link>
                </li>
              ))}
            </ul>
          </section>
        ))}
      </nav>
      <iframe
        key={`${page} ${theme}`}
        title={`The documentation's page: ${title}`}
        src={`/api/v1/documentation/${encodeURIComponent(page)}?theme=${theme}`}
        sandbox="allow-top-navigation-by-user-activation"
      />
    </div>
  );
}

/** A page of the documentation, by its address. */
export function DocumentationPage() {
  const { page } = documentationPageRoute.useParams();
  return <Documentation page={page} />;
}
