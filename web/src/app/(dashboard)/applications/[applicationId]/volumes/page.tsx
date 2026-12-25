import type { Metadata } from 'next';
import { VolumesView } from '@/features/applications/volumes-view';

export const metadata: Metadata = { title: 'Volumes' };

export default async function Page({ params }: PageProps<'/applications/[applicationId]/volumes'>) {
  const { applicationId } = await params;
  return <VolumesView applicationId={applicationId} />;
}
