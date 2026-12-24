import type { Metadata } from 'next';
import { ServerListView } from '@/features/servers/server-list';

export const metadata: Metadata = { title: 'Servers' };

export default function ServersPage() {
  return <ServerListView />;
}
