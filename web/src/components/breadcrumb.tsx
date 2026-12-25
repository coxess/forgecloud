import type { Route } from 'next';
import Link from 'next/link';

export function Breadcrumb<T extends string>({ items }: { items: Array<{ href: Route<T>; label: string }> }) {
  return (
    <nav aria-label="Breadcrumb" className="mb-2 text-sm text-muted-foreground">
      {items.map((item) => (
        <span key={item.href}>
          <Link href={item.href} className="underline-offset-4 hover:underline">
            {item.label}
          </Link>
          <span aria-hidden>{' / '}</span>
        </span>
      ))}
    </nav>
  );
}
