import type { Metadata } from 'next';
import Link from 'next/link';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { SetupForm } from '@/features/auth/setup-form';

export const metadata: Metadata = { title: 'Set up' };

export default function SetupPage() {
  return (
    <Card>
      <CardHeader>
        <CardTitle className="font-dot text-2xl font-extrabold">
          <h1>Set up ForgeCloud</h1>
        </CardTitle>
        <CardDescription>Create the first administrator account.</CardDescription>
      </CardHeader>
      <CardContent className="grid gap-4">
        <SetupForm />
        <p className="text-sm text-muted-foreground">
          Already set up?{' '}
          <Link href="/login" className="underline underline-offset-4">
            Sign in
          </Link>
          .
        </p>
      </CardContent>
    </Card>
  );
}
