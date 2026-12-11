/**
 * The Markdown subset notes take, as design/features/documentation.md sets
 * it: paragraphs and line breaks, headings at two levels, bold, italic,
 * inline code, code blocks, bulleted and numbered lists, and links to http
 * and https addresses. Anything else stays as written.
 */

export type Block =
  | { kind: "heading"; level: 1 | 2; text: string }
  | { kind: "paragraph"; lines: string[] }
  | { kind: "bullets"; items: string[] }
  | { kind: "numbers"; start: number; items: string[] }
  | { kind: "code"; text: string };

const fence = /^\s*```/;
const heading = /^(#{1,2})\s+(.+)$/;
const bullet = /^\s*[-*]\s+(.*)$/;
const number = /^\s*(\d{1,9})[.)]\s+(.*)$/;

/** Reads a note's blocks, from its lines. */
export function blocks(text: string): Block[] {
  const lines = text.split("\n");
  const out: Block[] = [];
  let i = 0;
  const at = (n: number) => lines[n] ?? "";
  while (i < lines.length) {
    const line = at(i);
    if (fence.test(line)) {
      const body: string[] = [];
      i++;
      while (i < lines.length && !fence.test(at(i))) {
        body.push(at(i));
        i++;
      }
      i++;
      out.push({ kind: "code", text: body.join("\n") });
      continue;
    }
    if (line.trim() === "") {
      i++;
      continue;
    }
    const h = heading.exec(line);
    if (h) {
      out.push({
        kind: "heading",
        level: h[1] === "#" ? 1 : 2,
        text: h[2] ?? "",
      });
      i++;
      continue;
    }
    if (bullet.test(line)) {
      const items: string[] = [];
      for (let m = bullet.exec(at(i)); m && i < lines.length;) {
        items.push(m[1] ?? "");
        i++;
        m = bullet.exec(at(i));
      }
      out.push({ kind: "bullets", items });
      continue;
    }
    const first = number.exec(line);
    if (first) {
      const items: string[] = [];
      for (let m = number.exec(at(i)); m && i < lines.length;) {
        items.push(m[2] ?? "");
        i++;
        m = number.exec(at(i));
      }
      out.push({ kind: "numbers", start: Number(first[1]), items });
      continue;
    }
    const paragraph: string[] = [];
    while (
      i < lines.length &&
      at(i).trim() !== "" &&
      !fence.test(at(i)) &&
      !heading.test(at(i)) &&
      !bullet.test(at(i)) &&
      !number.test(at(i))
    ) {
      paragraph.push(at(i));
      i++;
    }
    out.push({ kind: "paragraph", lines: paragraph });
  }
  return out;
}

export type Span =
  | { kind: "text"; text: string }
  | { kind: "code"; text: string }
  | { kind: "bold"; spans: Span[] }
  | { kind: "italic"; spans: Span[] }
  | { kind: "link"; href: string; spans: Span[] };

const inlinePatterns: { kind: string; pattern: RegExp }[] = [
  { kind: "code", pattern: /`([^`\n]+)`/ },
  { kind: "link", pattern: /\[([^\]\n]+)\]\(([^)\s]+)\)/ },
  { kind: "url", pattern: /\bhttps?:\/\/[^\s<>()]+/ },
  { kind: "bold", pattern: /\*\*([^*\n]+)\*\*/ },
  { kind: "italic", pattern: /\*([^*\s][^*\n]*)\*|\b_([^_\s][^_\n]*)_\b/ },
];

/** Whether an address is one a note may link to. */
function linkable(href: string): boolean {
  return /^https?:\/\/\S+$/i.test(href);
}

/** Reads the formatting within a line. */
export function spans(text: string): Span[] {
  const out: Span[] = [];
  let rest = text;
  while (rest !== "") {
    let best: { kind: string; match: RegExpExecArray } | null = null;
    for (const p of inlinePatterns) {
      const m = p.pattern.exec(rest);
      if (m && (best === null || m.index < best.match.index)) {
        best = { kind: p.kind, match: m };
      }
    }
    if (best === null) {
      out.push({ kind: "text", text: rest });
      break;
    }
    const { kind, match } = best;
    if (match.index > 0) {
      out.push({ kind: "text", text: rest.slice(0, match.index) });
    }
    let whole = match[0];
    switch (kind) {
      case "code":
        out.push({ kind: "code", text: match[1] ?? "" });
        break;
      case "link": {
        const href = match[2] ?? "";
        out.push(
          linkable(href)
            ? { kind: "link", href, spans: spans(match[1] ?? "") }
            : { kind: "text", text: whole },
        );
        break;
      }
      case "url": {
        // A sentence's punctuation after an address is not part of it.
        whole = whole.replace(/[.,;:!?]+$/, "");
        out.push({
          kind: "link",
          href: whole,
          spans: [{ kind: "text", text: whole }],
        });
        break;
      }
      case "bold":
        out.push({ kind: "bold", spans: spans(match[1] ?? "") });
        break;
      default:
        out.push({ kind: "italic", spans: spans(match[1] ?? match[2] ?? "") });
    }
    rest = rest.slice(match.index + whole.length);
  }
  return out;
}
