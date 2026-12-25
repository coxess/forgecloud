import type { Metadata } from 'next';
import { NewApplicationView } from '@/features/applications/new-application';

export const metadata: Metadata = { title: 'New application' };

export default async function Page({ params }: PageProps<'/projects/[projectId]/applications/new'>) {
  const { projectId } = await params;
  return <NewApplicationView projectId={projectId} />;
}
