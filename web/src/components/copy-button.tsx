'use client';

import { Check, Copy } from 'lucide-react';
import { useEffect, useState } from 'react';
import { Button } from '@/components/ui/button';

export function CopyButton({ value, what }: { value: string; what: string }) {
  const [result, setResult] = useState<'copied' | 'failed' | null>(null);

  useEffect(() => {
    if (result !== 'copied') return;
    const timer = setTimeout(() => setResult(null), 3_000);
    return () => clearTimeout(timer);
  }, [result]);

  async function copy() {
    try {
      // Throws outside secure contexts, where the clipboard API is missing.
      await navigator.clipboard.writeText(value);
      setResult('copied');
    } catch {
      setResult('failed');
    }
  }

  return (
    <div className="flex flex-wrap items-center gap-2">
      <Button type="button" variant="outline" size="sm" onClick={copy}>
        {result === 'copied' ? <Check aria-hidden /> : <Copy aria-hidden />}
        Copy {what}
      </Button>
      <span role="status" className="text-sm text-muted-foreground">
        {result === 'copied' ? 'Copied.' : null}
        {result === 'failed' ? 'Copy failed. Select the text and copy it yourself.' : null}
      </span>
    </div>
  );
}
