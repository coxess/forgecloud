import type { Metadata } from 'next';
import { DomainsView } from '@/features/applications/domains-view';

export const metadata: Metadata = { title: 'Domains' };

export default async function Page({ params }: PageProps<'/applications/[applicationId]/domains'>) {
  const { applicationId } = await params;
  return <DomainsView applicationId={applicationId} />;
}
