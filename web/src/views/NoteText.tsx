import { blocks, type Span, spans } from "../markdown";

function Spans({ list }: { list: Span[] }) {
  return list.map((s, i) => {
    switch (s.kind) {
      case "text":
        return s.text;
      case "code":
        return <code key={i}>{s.text}</code>;
      case "bold":
        return (
          <strong key={i}>
            <Spans list={s.spans} />
          </strong>
        );
      case "italic":
        return (
          <em key={i}>
            <Spans list={s.spans} />
          </em>
        );
      case "link":
        return (
          <a key={i} href={s.href} target="_blank" rel="noreferrer">
            <Spans list={s.spans} />
          </a>
        );
    }
  });
}

function Line({ text }: { text: string }) {
  return <Spans list={spans(text)} />;
}

/**
 * A note's text, in the Markdown subset notes take, rendered as page
 * elements, never as HTML, so a note cannot carry a script.
 */
export function NoteText({ text }: { text: string }) {
  return (
    <div className="note-text">
      {blocks(text).map((b, i) => {
        switch (b.kind) {
          case "heading":
            return b.level === 1 ? (
              <h3 key={i}>
                <Line text={b.text} />
              </h3>
            ) : (
              <h4 key={i}>
                <Line text={b.text} />
              </h4>
            );
          case "paragraph":
            return (
              <p key={i}>
                {b.lines.map((l, j) => (
                  <span key={j}>
                    {j > 0 && <br />}
                    <Line text={l} />
                  </span>
                ))}
              </p>
            );
          case "bullets":
            return (
              <ul key={i}>
                {b.items.map((item, j) => (
                  <li key={j}>
                    <Line text={item} />
                  </li>
                ))}
              </ul>
            );
          case "numbers":
            return (
              <ol key={i} start={b.start}>
                {b.items.map((item, j) => (
                  <li key={j}>
                    <Line text={item} />
                  </li>
                ))}
              </ol>
            );
          case "code":
            return (
              <pre key={i}>
                <code>{b.text}</code>
              </pre>
            );
        }
      })}
    </div>
  );
}
