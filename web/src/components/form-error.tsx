import { CircleAlert } from 'lucide-react';
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert';
import { ApiError, describeError } from '@/lib/api/errors';

export function FormError({ error }: { error: unknown }) {
  if (!error) return null;
  const { title, message, reference } = describeError(error);
  const fieldErrors = error instanceof ApiError ? error.fieldErrors : [];
  return (
    <Alert variant="destructive">
      <CircleAlert aria-hidden />
      <AlertTitle>{title}</AlertTitle>
      <AlertDescription>
        <p>{message}</p>
        {fieldErrors.length > 0 ? (
          <ul className="list-disc pl-4">
            {fieldErrors.map((fieldError) => (
              <li key={`${fieldError.field}:${fieldError.code}`}>
                {fieldError.field}: {fieldError.message}
              </li>
            ))}
          </ul>
        ) : null}
        {reference ? <p className="font-mono text-xs">Reference: {reference}</p> : null}
      </AlertDescription>
    </Alert>
  );
}

export function fieldErrorFor(error: unknown, field: string): string | undefined {
  return error instanceof ApiError
    ? error.fieldErrors.find((fieldError) => fieldError.field === field)?.message
    : undefined;
}
