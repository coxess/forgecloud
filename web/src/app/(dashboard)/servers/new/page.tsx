import type { Metadata } from 'next';
import { AddServerView } from '@/features/servers/add-server';

export const metadata: Metadata = { title: 'Add server' };

export default function AddServerPage() {
  return <AddServerView />;
}
