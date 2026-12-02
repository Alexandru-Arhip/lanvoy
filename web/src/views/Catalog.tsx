import { useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, message } from "../api/client";

function size(bytes: number): string {
  const gib = 1024 ** 3;
  return bytes >= gib
    ? `${(bytes / gib).toFixed(1)} GiB`
    : `${String(Math.round(bytes / 1024 ** 2))} MiB`;
}

/**
 * The catalog: the versions Lanvoy offers, until their publishers' support
 * ends, and their installation images on the Lanvoy machine.
 */
export function Catalog() {
  const navigate = useNavigate();
  const catalog = $api.useQuery("get", "/catalog");
  const session = $api.useQuery("get", "/session");
  const download = $api.useMutation("post", "/catalog/{image}/download");
  const proxy = $api.useMutation("post", "/catalog/proxy", {
    onSuccess: (p: { change: number }) =>
      navigate({ to: "/changes/$change", params: { change: p.change } }),
  });
  const [address, setAddress] = useState<string | null>(null);
  const admin = session.data?.role === "admin";

  if (catalog.isError) {
    return <p role="alert">{message(catalog.error)}</p>;
  }
  if (!catalog.data) {
    return <p>Loading…</p>;
  }
  const c = catalog.data;
  const previewProxy = (event: SubmitEvent) => {
    event.preventDefault();
    proxy.mutate({ body: { proxy: address ?? c.proxy } });
  };

  return (
    <>
      <h1>Catalog</h1>
      <p>
        Lanvoy offers each version while its publisher supports it with security
        updates. It downloads each installation image from its publisher and
        checks it against the publisher&apos;s signature, the first time an
        installation needs it or when asked here. Guests start from each
        system&apos;s cloud image and from Proxmox&apos;s templates, checked the
        same way, except Debian&apos;s cloud image: Debian signs no checksums
        for it, so Lanvoy checks it against the ones Debian&apos;s server lists
        over HTTPS.
      </p>
      <table>
        <thead>
          <tr>
            <th>Version</th>
            <th>Support ends</th>
            <th>Image</th>
            <th />
          </tr>
        </thead>
        <tbody>
          {c.releases.map((r) => {
            const guests = [
              { image: r.cloud, label: `${r.name} cloud image` },
              { image: r.template, label: `${r.name} template` },
            ];
            return [
              <tr key={r.id} data-testid={`release-${r.id}`}>
                <td>{r.name}</td>
                <td>
                  {r.until}
                  {!r.offered && ", no longer offered"}
                </td>
                <td>
                  {r.state}
                  {r.state === "checked" && `: ${r.file}, ${size(r.size)}`}
                  {r.state === "refused" && `: ${r.reason}`}
                </td>
                <td>
                  {r.offered && r.state !== "downloading" && (
                    <button
                      type="button"
                      onClick={() => {
                        download.mutate({ params: { path: { image: r.id } } });
                      }}
                    >
                      Download {r.name} now
                    </button>
                  )}
                </td>
              </tr>,
              ...guests.map(({ image, label }) =>
                image ? (
                  <tr key={image.id} data-testid={`image-${image.id}`}>
                    <td>{label}</td>
                    <td />
                    <td>
                      {image.state}
                      {image.state === "checked" &&
                        `: ${image.file}, ${size(image.size)}`}
                      {image.state === "refused" && `: ${image.reason}`}
                    </td>
                    <td>
                      {r.offered && image.state !== "downloading" && (
                        <button
                          type="button"
                          onClick={() => {
                            download.mutate({
                              params: { path: { image: image.id } },
                            });
                          }}
                        >
                          Download the {label} now
                        </button>
                      )}
                    </td>
                  </tr>
                ) : null,
              ),
            ];
          })}
        </tbody>
      </table>
      {download.isError && <p role="alert">{message(download.error)}</p>}
      <section>
        <h2>Proxy</h2>
        <p data-testid="proxy">
          {c.proxy
            ? `Lanvoy downloads through ${c.proxy}.`
            : "Lanvoy downloads directly from the publishers."}
        </p>
        {admin && (
          <form onSubmit={previewProxy}>
            <label>
              The company&apos;s HTTPS proxy, empty for none{" "}
              <input
                placeholder="http://proxy.example.com:3128"
                value={address ?? c.proxy}
                onChange={(e) => {
                  setAddress(e.target.value);
                }}
              />
            </label>{" "}
            <button type="submit" disabled={proxy.isPending}>
              Preview setting the proxy
            </button>
          </form>
        )}
        {proxy.isError && <p role="alert">{message(proxy.error)}</p>}
      </section>
    </>
  );
}
