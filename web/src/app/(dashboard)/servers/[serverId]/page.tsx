import type { Metadata } from 'next';
import { ServerDetailView } from '@/features/servers/server-detail';

export const metadata: Metadata = { title: 'Server' };

export default async function ServerPage({ params }: PageProps<'/servers/[serverId]'>) {
  const { serverId } = await params;
  return <ServerDetailView serverId={serverId} />;
}
