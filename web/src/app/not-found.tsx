import Link from 'next/link';

// Replaces the Next.js default, whose inline styles the CSP would block.
export default function NotFound() {
  return (
    <main className="mx-auto grid max-w-md gap-3 px-4 py-16 text-center">
      <h1 className="text-2xl font-semibold">Page not found</h1>
      <p className="text-muted-foreground">There is nothing at this address.</p>
      <p>
        <Link href="/" className="underline underline-offset-4">
          Go to the overview
        </Link>
      </p>
    </main>
  );
}
