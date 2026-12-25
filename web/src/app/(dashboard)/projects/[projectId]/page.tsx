import type { Metadata } from 'next';
import { ProjectDetailView } from '@/features/projects/project-detail';

export const metadata: Metadata = { title: 'Project' };

export default async function Page({ params }: PageProps<'/projects/[projectId]'>) {
  const { projectId } = await params;
  return <ProjectDetailView projectId={projectId} />;
}
