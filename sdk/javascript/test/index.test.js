import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { after, before, beforeEach, test } from 'node:test';
import { LeapMailr, LeapMailrError, submitForm } from '../index.js';

let server, url, seen, answers;
before(async () => {
  server = createServer(async (req, res) => {
    let body = '';
    for await (const part of req) body += part;
    seen.push({ method: req.method, path: req.url, headers: req.headers, body: req.headers['content-type']?.startsWith('multipart/') ? body : body && JSON.parse(body) });
    const [status, data] = answers.length > 1 ? answers.shift() : answers[0];
    if (status === 0) return req.socket.destroy();
    res.writeHead(status, { 'Content-Type': 'application/json' }).end(data === undefined ? '' : JSON.stringify(data));
  });
  await new Promise((done) => server.listen(0, '127.0.0.1', done));
  url = `http://127.0.0.1:${server.address().port}`;
});
after(() => server.close());
beforeEach(() => { seen = []; answers = [[202, { data: { email_id: 'e1', status: 'queued' } }]]; });

test('send', async () => {
  const mail = new LeapMailr('sk_live_x', { url: `${url}/api/v1/` });
  const result = await mail.send({
    to: { email: 'a@example.com', name: 'A' }, from: 'shop@example.com', template: 't1', data: { name: 'A' }, replyTo: 'r@example.com',
    sendAt: new Date('2027-01-15T09:00:00Z'), attachments: [{ filename: 'a.txt', content: new TextEncoder().encode('héllo'), type: 'text/plain' }], idempotencyKey: 'order-1',
  });
  assert.deepEqual(result, { id: 'e1', status: 'queued' });
  assert.equal(seen[0].path, '/api/v1/email/send');
  assert.equal(seen[0].headers.authorization, 'Bearer sk_live_x');
  assert.equal(seen[0].headers['idempotency-key'], 'order-1');
  assert.deepEqual(seen[0].body, {
    template_id: 't1', from_email: 'shop@example.com', schedule_at: '2027-01-15T09:00:00.000Z', to_email: 'a@example.com', to_name: 'A',
    template_params: { name: 'A' }, reply_to: 'r@example.com', attachments: [{ filename: 'a.txt', content_type: 'text/plain', content: 'aMOpbGxv' }],
  });
});

test('a repeated try uses the same key, so nothing is sent twice', async () => {
  answers = [[0], [503], [202, { data: { email_id: 'e2', status: 'queued' } }]];
  assert.equal((await new LeapMailr('k', { url }).send({ to: 'a@example.com', subject: 's', text: 't' })).id, 'e2');
  assert.equal(seen.length, 3);
  assert.equal(new Set(seen.map((r) => r.headers['idempotency-key'])).size, 1);
});

test('things that could happen twice are tried once', async () => {
  answers = [[503]];
  const mail = new LeapMailr('k', { url });
  await assert.rejects(mail.sendMany({ template: 't', to: ['a@example.com'] }), { status: 503 });
  await assert.rejects(submitForm('f', { message: 'hi' }, { url }), { status: 503 });
  assert.equal(seen.length, 2);
});

test('errors say what the API said', async () => {
  answers = [[400, { error: 'Template not found', code: 'INVALID_REQUEST' }]];
  await assert.rejects(new LeapMailr('k', { url }).send({ to: 'a@example.com', template: 'x' }), (e) => (
    e instanceof LeapMailrError && e.message === 'Template not found' && e.status === 400 && e.code === 'INVALID_REQUEST'));
  assert.equal(seen.length, 1);
  await assert.rejects(submitForm('f', {}, { url: 'http://127.0.0.1:1' }), { status: 0, message: 'LeapMailr could not be reached' });
});

test('sendMany, get and cancel', async () => {
  const mail = new LeapMailr('k', { url });
  answers = [[202, { data: { batch_id: 'b', email_ids: ['1'], skipped: [] } }], [200, { data: { id: '1', status: 'sent' } }], [200, {}]];
  assert.deepEqual(await mail.sendMany({ template: 't', data: { shop: 'F' }, to: ['a@example.com', { email: 'b@example.com', data: { n: 1 } }] }), { batchId: 'b', ids: ['1'], skipped: [] });
  assert.deepEqual(seen[0].body, { template_id: 't', default_params: { shop: 'F' }, recipients: [{ email: 'a@example.com' }, { email: 'b@example.com', template_params: { n: 1 } }] });
  assert.equal((await mail.get('1')).status, 'sent');
  await mail.cancel('1');
  assert.deepEqual(seen.slice(1).map((r) => `${r.method} ${r.path}`), ['GET /api/v1/emails/1', 'POST /api/v1/emails/1/cancel']);
});

test('submitForm joins repeated fields and sends no key', async () => {
  answers = [[200, { status: 'success' }]];
  const form = new FormData();
  form.append('email', 'a@example.com'); form.append('topic', 'one'); form.append('topic', 'two');
  await submitForm('form_1', form, { url });
  assert.equal(seen[0].path, '/api/v1/f/form_1');
  assert.equal(seen[0].headers.authorization, undefined);
  assert.deepEqual(seen[0].body, { email: 'a@example.com', topic: 'one, two' });
});

test('submitForm sends files, and leaves out empty file fields', async () => {
  answers = [[200, { status: 'success' }]];
  const form = new FormData();
  form.append('email', 'a@example.com'); form.append('cv', new File([], ''));
  await submitForm('f', form, { url });
  assert.deepEqual(seen[0].body, { email: 'a@example.com' });
  form.append('photo', new File(['hello'], 'a.txt'));
  await submitForm('f', form, { url });
  assert.match(seen[1].headers['content-type'], /^multipart\/form-data; boundary=/);
  assert.match(seen[1].body, /filename="a.txt"[\s\S]*hello/);
});

test('an API key is refused in a web page', () => {
  globalThis.document = {};
  try {
    assert.throws(() => new LeapMailr('sk_live_x'), /Anyone can read/);
  } finally {
    delete globalThis.document;
  }
});
