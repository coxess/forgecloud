import type { Metadata } from 'next';
import { DeploymentDetailView } from '@/features/deployments/deployment-detail';

export const metadata: Metadata = { title: 'Deployment' };

export default async function Page({ params }: PageProps<'/deployments/[deploymentId]'>) {
  const { deploymentId } = await params;
  return <DeploymentDetailView deploymentId={deploymentId} />;
}
