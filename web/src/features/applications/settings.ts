import type { UpdateApplicationRequest } from '@/lib/api/types';
import { formText } from '@/lib/form';

export type ApplicationSettings = UpdateApplicationRequest & {
  name: string;
  git_url: string;
  git_branch: string;
  container_port: number;
};

/**
 * Form values as the API expects them. Empty optional fields are left out so the
 * server applies or keeps its default, except the two nullable ones, which clear.
 */
export function readSettings(form: FormData): ApplicationSettings {
  const settings: ApplicationSettings = {
    name: formText(form, 'name'),
    git_url: formText(form, 'git_url'),
    git_branch: formText(form, 'git_branch'),
    container_port: Number(formText(form, 'container_port')),
    health_path: formText(form, 'health_path') || null,
  };
  // Absent when the user may not list credentials: leave the current one.
  if (form.has('git_credential_id')) settings.git_credential_id = formText(form, 'git_credential_id') || null;
  for (const name of ['context_dir', 'dockerfile_path'] as const) {
    const value = formText(form, name);
    if (value) settings[name] = value;
  }
  for (const name of ['health_timeout_seconds', 'memory_mb', 'cpu_millis'] as const) {
    const value = formText(form, name);
    if (value) settings[name] = Number(value);
  }
  return settings;
}
