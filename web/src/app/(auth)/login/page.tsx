import type { Metadata } from 'next';
import Link from 'next/link';
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card';
import { LoginForm } from '@/features/auth/login-form';
import { safeRedirectPath } from '@/lib/redirect';

export const metadata: Metadata = { title: 'Sign in' };

export default async function LoginPage({ searchParams }: PageProps<'/login'>) {
  const { next } = await searchParams;
  return (
    <Card>
      <CardHeader>
        <CardTitle className="font-dot text-2xl font-extrabold">
          <h1>Sign in to ForgeCloud</h1>
        </CardTitle>
      </CardHeader>
      <CardContent className="grid gap-4">
        <LoginForm next={safeRedirectPath(next)} />
        <p className="text-sm text-muted-foreground">
          New installation?{' '}
          <Link href="/setup" className="underline underline-offset-4">
            Set up the first administrator
          </Link>
          .
        </p>
      </CardContent>
    </Card>
  );
}
