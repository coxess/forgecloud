'use client';

import './globals.css';

// Replaces the Next.js default, whose inline styles the CSP would block.
export default function GlobalError({ reset }: { reset: () => void }) {
  return (
    <html lang="en">
      <body>
        <title>Something went wrong · ForgeCloud</title>
        <main role="alert" className="mx-auto grid max-w-md justify-items-center gap-3 px-4 py-16 text-center">
          <h1 className="text-2xl font-semibold">Something went wrong</h1>
          <button type="button" onClick={reset} className="underline underline-offset-4">
            Try again
          </button>
        </main>
      </body>
    </html>
  );
}
