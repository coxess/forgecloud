import type { Metadata } from 'next';
import { SettingsView } from '@/features/applications/settings-view';

export const metadata: Metadata = { title: 'Settings' };

export default async function Page({ params }: PageProps<'/applications/[applicationId]/settings'>) {
  const { applicationId } = await params;
  return <SettingsView applicationId={applicationId} />;
}
