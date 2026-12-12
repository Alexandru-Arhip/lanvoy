/**
 * Fetches a file the API serves as an attachment and saves it under the
 * name it gives, or throws the API's reason, such as an export refused for
 * a secret it would hold.
 */
export async function download(path: string): Promise<void> {
  const response = await fetch(
    new Request(new URL(`/api/v1${path}`, window.location.origin), {
      credentials: "same-origin",
    }),
  );
  if (!response.ok) {
    let reason = "Something went wrong.";
    try {
      const body = (await response.json()) as { message?: string };
      if (body.message) {
        reason = body.message;
      }
    } catch {
      // The reason stays the general one.
    }
    throw new Error(reason);
  }
  const name =
    /filename="([^"]+)"/.exec(
      response.headers.get("Content-Disposition") ?? "",
    )?.[1] ?? "lanvoy-documentation";
  const url = URL.createObjectURL(await response.blob());
  const link = document.createElement("a");
  link.href = url;
  link.download = name;
  document.body.append(link);
  link.click();
  link.remove();
  // The browser has the file once the save starts.
  setTimeout(() => {
    URL.revokeObjectURL(url);
  }, 60_000);
}
