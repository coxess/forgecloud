'use client';

import type { Route } from 'next';
import Link from 'next/link';
import { usePathname } from 'next/navigation';
import type { ReactNode } from 'react';
import { OfflineBanner } from '@/components/offline-banner';
import { useSession } from '@/features/auth/session';
import { SignOutButton } from '@/features/auth/sign-out-button';

const NAVIGATION: ReadonlyArray<{ href: Route; label: string }> = [
  { href: '/', label: 'Overview' },
  { href: '/projects', label: 'Projects' },
  { href: '/servers', label: 'Servers' },
];

export function AppShell({ children }: { children: ReactNode }) {
  const pathname = usePathname();
  const user = useSession().data?.user;

  return (
    <>
      <a
        href="#content"
        className="sr-only focus:not-sr-only focus:absolute focus:top-2 focus:left-2 focus:z-50 focus:rounded-md focus:bg-background focus:px-3 focus:py-2 focus:shadow-md"
      >
        Skip to content
      </a>
      <header className="px-4 pt-3">
        <div className="glass mx-auto flex max-w-6xl flex-wrap items-center gap-x-6 gap-y-2 rounded-3xl px-5 py-3">
          <Link href="/" className="flex items-center gap-2 font-dot text-xl font-extrabold">
            <span aria-hidden className="size-2.5 rounded-full bg-signal" />
            ForgeCloud
          </Link>
          <nav aria-label="Main">
            <ul className="flex gap-1">
              {NAVIGATION.map(({ href, label }) => {
                const current =
                  href === '/'
                    ? pathname === '/'
                    : pathname.startsWith(href) ||
                      (href === '/projects' && /^\/(applications|deployments)\//.test(pathname));
                return (
                  <li key={href}>
                    <Link
                      href={href}
                      aria-current={current ? 'page' : undefined}
                      className="rounded-full px-3 py-1.5 text-sm text-muted-foreground hover:bg-accent hover:text-accent-foreground aria-[current=page]:bg-primary aria-[current=page]:font-medium aria-[current=page]:text-primary-foreground"
                    >
                      {label}
                    </Link>
                  </li>
                );
              })}
            </ul>
          </nav>
          <div className="ml-auto flex items-center gap-3">
            {user ? (
              <span className="text-sm text-muted-foreground" title={user.email}>
                {user.display_name}
              </span>
            ) : null}
            <SignOutButton />
          </div>
        </div>
      </header>
      <OfflineBanner />
      <main id="content" tabIndex={-1} className="mx-auto max-w-6xl px-4 py-6">
        {children}
      </main>
    </>
  );
}
