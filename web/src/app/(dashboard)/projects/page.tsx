import type { Metadata } from 'next';
import { ProjectListView } from '@/features/projects/project-list';

export const metadata: Metadata = { title: 'Projects' };

export default function Page() {
  return <ProjectListView />;
}
