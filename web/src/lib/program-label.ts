/**
 * A short name for a programme, for headings and buttons. A programme's description is whatever its rule says, and for some programmes it is the whole of the
 * society's terms (hundreds of characters), which made the Apply page a wall of text before anything to do. A description short enough to read as a name is used
 * as it is; a longer one is replaced by the programme's id written out ("deroyale-loan" -> "Deroyale loan"), and the full text is offered separately.
 */
export const SHORT_PROGRAM_NAME = 60;

type Named = { id: string; description?: string };

export function programLabel(p: Named): string {
  const d = (p.description ?? "").trim();
  if (d !== "" && d.length <= SHORT_PROGRAM_NAME) return d;
  const id = p.id.replace(/[-_]+/g, " ").trim();
  return id === "" ? "Programme" : id.charAt(0).toUpperCase() + id.slice(1);
}

/** The full description, when the label is not already it. Empty when there is nothing more to say. */
export function programDetail(p: Named): string {
  const d = (p.description ?? "").trim();
  return d !== "" && programLabel(p) !== d ? d : "";
}
