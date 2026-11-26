/** A machine one may choose for a change. */
export interface Choice {
  id: number;
  hostName: string;
}

/**
 * Checkboxes for the machines a change acts on: every one of choices, with
 * those chosen ticked.
 */
export function MachinePicker({
  legend,
  choices,
  chosen,
  onChange,
}: {
  legend: string;
  choices: Choice[];
  chosen: number[];
  onChange: (chosen: number[]) => void;
}) {
  return (
    <fieldset>
      <legend>{legend}</legend>
      {choices.length === 0 && <p>No machine to choose.</p>}
      {choices.map((c) => (
        <label key={c.id}>
          <input
            type="checkbox"
            checked={chosen.includes(c.id)}
            onChange={(e) => {
              onChange(
                e.target.checked
                  ? [...chosen, c.id]
                  : chosen.filter((id) => id !== c.id),
              );
            }}
          />
          {c.hostName}
        </label>
      ))}
    </fieldset>
  );
}
