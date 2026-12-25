import { expect, test } from 'bun:test';
import { watchDeployment, type SocketLike } from './live';
import { appendLines, stripAnsi } from './log-buffer';

const line = (seq: number) => ({ seq, stream: 'stdout' as const, phase: 'building', logged_at: '', content: `l${seq}` });

test('appendLines drops duplicates from the other source', () => {
  const lines = appendLines([line(1), line(2)], [line(2), line(3), line(3)]);
  expect(lines.map((item) => item.seq)).toEqual([1, 2, 3]);
  expect(appendLines(lines, [line(1)])).toBe(lines);
});

test('stripAnsi removes colour codes', () => {
  expect(stripAnsi('\u001b[32mok\u001b[0m')).toBe('ok');
});

test('subscribes, reports live, and resumes after the last line on reconnect', () => {
  const sockets: Array<SocketLike & { sent: string[]; closed: boolean }> = [];
  const retries: Array<() => void> = [];
  const live: boolean[] = [];
  let seq = 4;
  const stop = watchDeployment(
    {
      deploymentId: 'd1',
      afterSeq: () => seq,
      onLines: (lines) => (seq = lines[0]!.seq),
      onStatus: () => {},
      onLive: (value) => live.push(value),
    },
    () => {
      const socket = {
        onopen: null,
        onmessage: null,
        onclose: null,
        sent: [] as string[],
        closed: false,
        send(data: string) {
          this.sent.push(data);
        },
        close() {
          this.closed = true;
        },
      };
      sockets.push(socket);
      return socket;
    },
    (run) => {
      retries.push(run);
      return () => {};
    },
  );

  const receive = (message: object) => sockets.at(-1)!.onmessage!({ data: JSON.stringify(message) });
  sockets[0]!.onopen!();
  expect(JSON.parse(sockets[0]!.sent[1]!)).toMatchObject({ topic: 'deployment.logs', resource_id: 'd1', after_seq: 4 });
  receive({ type: 'subscribed', id: 'status' });
  receive({ type: 'subscribed', id: 'logs' });
  receive({ type: 'event', id: 'logs', topic: 'deployment.logs', data: line(5) });
  sockets[0]!.onclose!();
  retries[0]!();
  sockets[1]!.onopen!();
  expect(JSON.parse(sockets[1]!.sent[1]!).after_seq).toBe(5);
  expect(live).toEqual([true, false]);

  stop();
  expect(sockets[1]!.closed).toBe(true);
});
