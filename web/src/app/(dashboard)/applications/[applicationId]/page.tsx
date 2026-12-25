import type { Metadata } from 'next';
import { ApplicationDeploymentsView } from '@/features/deployments/deployment-history';

export const metadata: Metadata = { title: 'Application' };

export default async function Page({ params }: PageProps<'/applications/[applicationId]'>) {
  const { applicationId } = await params;
  return <ApplicationDeploymentsView applicationId={applicationId} />;
}
