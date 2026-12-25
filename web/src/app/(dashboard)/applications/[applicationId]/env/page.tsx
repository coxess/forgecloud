import type { Metadata } from 'next';
import { EnvView } from '@/features/applications/env-view';

export const metadata: Metadata = { title: 'Variables' };

export default async function Page({ params }: PageProps<'/applications/[applicationId]/env'>) {
  const { applicationId } = await params;
  return <EnvView applicationId={applicationId} />;
}
