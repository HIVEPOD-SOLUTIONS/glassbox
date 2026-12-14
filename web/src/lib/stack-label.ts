/** The top-bar label for this deployment, from the list of simulated parts the API reports. null = not known, show nothing. */
export type StackLabel = { text: string; title: string; live: boolean };

export function stackLabel(simulated: string[] | null | undefined): StackLabel | null {
  if (!Array.isArray(simulated)) return null;
  if (simulated.length === 0) return { text: "Live", live: true, title: "Payouts, anchoring and signing run for real on this deployment." };
  return {
    text: "Dev stack",
    live: false,
    title: `Still simulated here: ${simulated.join(", ")}.`,
  };
}

/** Staff roles as people say them (the API uses snake_case ids). */
export function roleLabel(role: string): string {
  return ({ admin: "Admin", program_lead: "Programme lead", reviewer: "Reviewer" } as Record<string, string>)[role] ?? role.replace(/_/g, " ");
}
