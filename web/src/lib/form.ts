/** Trimmed text of one form field, empty if absent. */
export function formText(form: FormData, name: string): string {
  return String(form.get(name) ?? '').trim();
}
