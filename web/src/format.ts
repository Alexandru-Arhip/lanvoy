/** A date and time as the reader's locale writes it. */
export function when(iso: string): string {
  return new Date(iso).toLocaleString();
}
