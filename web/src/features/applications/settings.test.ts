import { expect, test } from 'bun:test';
import { readSettings } from './settings';

function form(values: Record<string, string>) {
  const data = new FormData();
  for (const [key, value] of Object.entries(values)) data.set(key, value);
  return data;
}

const required = { name: ' Web ', git_url: 'https://example.com/a.git', git_branch: 'main', container_port: '3000' };

test('leaves out empty optional fields and keeps an unlisted credential', () => {
  expect(readSettings(form({ ...required, context_dir: '', memory_mb: '' }))).toEqual({
    name: 'Web',
    git_url: 'https://example.com/a.git',
    git_branch: 'main',
    container_port: 3000,
    health_path: null,
  });
});

test('clears the credential when None is chosen and converts numbers', () => {
  const settings = readSettings(form({ ...required, git_credential_id: '', memory_mb: '512' }));
  expect(settings.git_credential_id).toBeNull();
  expect(settings.memory_mb).toBe(512);
});
