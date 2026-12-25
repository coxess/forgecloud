'use client';

import { useState, type ReactNode } from 'react';
import { Button } from '@/components/ui/button';

/** A destructive action that needs a second press. */
export function ConfirmButton({
  children,
  confirmLabel,
  onConfirm,
  disabled,
  label,
}: {
  children: ReactNode;
  confirmLabel: string;
  onConfirm: () => void;
  disabled?: boolean;
  /** Accessible name, when the visible text alone is ambiguous in a list. */
  label?: string;
}) {
  const [armed, setArmed] = useState(false);
  if (!armed) {
    return (
      <Button type="button" variant="outline" size="sm" disabled={disabled} aria-label={label} onClick={() => setArmed(true)}>
        {children}
      </Button>
    );
  }
  return (
    <span className="inline-flex gap-1">
      <Button
        type="button"
        variant="destructive"
        size="sm"
        autoFocus
        disabled={disabled}
        onClick={() => {
          setArmed(false);
          onConfirm();
        }}
      >
        {confirmLabel}
      </Button>
      <Button type="button" variant="ghost" size="sm" onClick={() => setArmed(false)}>
        Keep
      </Button>
    </span>
  );
}
