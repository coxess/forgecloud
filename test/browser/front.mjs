// The front of the Control Plane and the test DNS. In production Caddy sends
// /api and /install to the server and everything else to the dashboard.
import dgram from 'node:dgram';
import { readFileSync } from 'node:fs';
import http from 'node:http';
import https from 'node:https';
import net from 'node:net';

const [certificate, key] = process.argv.slice(2);
const portOf = (url) => (/^\/(api\/|install\/|readyz)/.test(url) ? 8080 : 3000);

const front = https.createServer({ cert: readFileSync(certificate), key: readFileSync(key) }, (req, res) => {
  const headers = { ...req.headers, 'x-forwarded-for': req.socket.remoteAddress, 'x-forwarded-proto': 'https' };
  const upstream = http.request(
    { host: '127.0.0.1', port: portOf(req.url), method: req.method, path: req.url, headers },
    (answer) => {
      res.writeHead(answer.statusCode, answer.headers);
      answer.pipe(res);
    },
  );
  upstream.on('error', () => res.writeHead(502).end());
  req.pipe(upstream);
});

// WebSocket: replay the request head, then join the two sockets.
front.on('upgrade', (req, socket, head) => {
  const upstream = net.connect(portOf(req.url), '127.0.0.1', () => {
    let request = `${req.method} ${req.url} HTTP/1.1\r\n`;
    for (let i = 0; i < req.rawHeaders.length; i += 2) request += `${req.rawHeaders[i]}: ${req.rawHeaders[i + 1]}\r\n`;
    upstream.write(`${request}\r\n`);
    upstream.write(head);
    socket.pipe(upstream).pipe(socket);
  });
  upstream.on('error', () => socket.destroy());
  socket.on('error', () => upstream.destroy());
});
front.listen(8443, '127.0.0.1');

// DNS: the application's A record is the registered address of the server.
// Everything else does not exist.
const APP = 'app.m1.internal';
const dns = dgram.createSocket('udp4');
dns.on('message', (query, from) => {
  const labels = [];
  let at = 12;
  while (query[at]) {
    labels.push(query.toString('ascii', at + 1, at + 1 + query[at]));
    at += query[at] + 1;
  }
  const end = at + 5;
  const known = labels.join('.').toLowerCase() === APP;
  const answer = known && query.readUInt16BE(at + 1) === 1;
  const header = Buffer.alloc(12);
  query.copy(header, 0, 0, 2);
  header.writeUInt16BE(known ? 0x8580 : 0x8583, 2);
  header.writeUInt16BE(1, 4);
  header.writeUInt16BE(answer ? 1 : 0, 6);
  // Pointer to the question's name, type A, class IN, TTL 1, 203.0.113.10.
  const record = Buffer.from([0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 1, 0, 4, 203, 0, 113, 10]);
  dns.send(Buffer.concat([header, query.subarray(12, end), answer ? record : Buffer.alloc(0)]), from.port, from.address);
});
dns.bind(5353, '127.0.0.1');
