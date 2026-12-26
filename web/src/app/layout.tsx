import type { Metadata } from 'next';
import { Doto } from 'next/font/google';
import { connection } from 'next/server';
import type { ReactNode } from 'react';
import { Providers } from '@/components/providers';
import './globals.css';

// Dot matrix display face. next/font downloads it at build time and serves it from this origin.
const doto = Doto({ subsets: ['latin'], variable: '--font-doto' });

export const metadata: Metadata = {
  title: { default: 'ForgeCloud', template: '%s · ForgeCloud' },
  description: 'Self-hosted application deployment platform',
  robots: { index: false, follow: false },
};

export default async function RootLayout({ children }: { children: ReactNode }) {
  // The CSP nonce differs on every request, so no page may be prerendered.
  await connection();
  return (
    <html lang="en" className={doto.variable}>
      <body className="min-h-dvh">
        <Providers>{children}</Providers>
      </body>
    </html>
  );
}
