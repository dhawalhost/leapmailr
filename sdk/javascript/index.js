const HOSTED = 'https://api.leapmailr.dhawalhost.com';

/** What the API said when it refused a request. */
export class LeapMailrError extends Error {
  constructor(message, status = 0, code) {
    super(message);
    this.name = 'LeapMailrError';
    this.status = status;
    this.code = code;
  }
}

const wait = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

/**
 * Sends one request. `repeat` says that doing it twice does no harm, so a lost
 * connection or a server error is tried two more times.
 */
async function call(url, { method, headers, body, repeat, timeout, fetch }) {
  for (let left = repeat ? 2 : 0; ; left -= 1) {
    let response;
    let problem;
    try {
      response = await fetch(url, { method, headers, body, signal: AbortSignal.timeout(timeout) });
    } catch (cause) {
      problem = new LeapMailrError(cause?.name === 'TimeoutError' ? 'LeapMailr took too long to answer' : 'LeapMailr could not be reached');
      problem.cause = cause;
    }
    if (response && response.status < 500) {
      const text = await response.text();
      let data;
      try {
        data = text ? JSON.parse(text) : undefined;
      } catch {
        data = text;
      }
      if (response.ok) return data;
      throw new LeapMailrError(data?.error ?? `LeapMailr answered ${response.status}`, response.status, data?.code);
    }
    problem ??= new LeapMailrError(`LeapMailr answered ${response.status}`, response.status);
    if (left <= 0) throw problem;
    await wait(500 * (3 - left));
  }
}

const base = (url) => `${(url ?? HOSTED).replace(/\/+$/, '').replace(/\/api\/v1$/, '')}/api/v1`;
const person = (value) => (typeof value === 'string' ? { email: value } : value);
const time = (value) => (value instanceof Date ? value.toISOString() : value);

async function base64(content) {
  if (typeof content === 'string') return content;
  const bytes = new Uint8Array(content instanceof Blob ? await content.arrayBuffer() : content);
  let out = '';
  for (let i = 0; i < bytes.length; i += 0x8000) out += String.fromCharCode(...bytes.subarray(i, i + 0x8000));
  return btoa(out);
}

const shared = (email) => ({
  template_id: email.template,
  subject: email.subject,
  service_id: email.provider,
  from_email: email.from && person(email.from).email,
  from_name: email.from && person(email.from).name,
  schedule_at: time(email.sendAt),
  enable_tracking: email.track,
  include_unsubscribe: email.unsubscribe,
});

/** Sends and reads emails. For servers only, because the key is secret. */
export class LeapMailr {
  #key;
  #options;

  constructor(key, { url, timeout = 30_000, fetch = globalThis.fetch } = {}) {
    if (!key) throw new TypeError('LeapMailr needs an API key');
    if (typeof document !== 'undefined') {
      throw new Error('Anyone can read an API key in a web page. Call LeapMailr from your server, or use submitForm.');
    }
    this.#key = key;
    this.#options = { base: base(url), timeout, fetch };
  }

  /** Calls any other part of the API, such as `request('GET', '/contacts')`. */
  request(method, path, body, { headers, repeat = method === 'GET' } = {}) {
    const { base, timeout, fetch } = this.#options;
    return call(base + path, {
      method,
      headers: { Authorization: `Bearer ${this.#key}`, ...(body && { 'Content-Type': 'application/json' }), ...headers },
      body: body && JSON.stringify(body),
      repeat,
      timeout,
      fetch,
    });
  }

  /** Puts one email on the queue. */
  async send(email) {
    const to = person(email.to);
    const attachments = email.attachments && await Promise.all(email.attachments.map(async (file) => ({
      filename: file.filename,
      content_type: file.type,
      content: await base64(file.content),
    })));
    const { data } = await this.request('POST', '/email/send', {
      ...shared(email),
      to_email: to.email,
      to_name: to.name,
      template_params: email.data,
      html: email.html,
      text: email.text,
      reply_to: email.replyTo,
      attachments,
    }, { headers: { 'Idempotency-Key': email.idempotencyKey ?? crypto.randomUUID() }, repeat: true });
    return { id: data.email_id, status: data.status };
  }

  /** Sends a template to up to 1,000 people, each with their own values. */
  async sendMany(email) {
    const { data } = await this.request('POST', '/email/send-bulk', {
      ...shared(email),
      default_params: email.data,
      recipients: email.to.map(person).map(({ email, name, data }) => ({ email, name, template_params: data })),
    });
    return { batchId: data.batch_id, ids: data.email_ids, skipped: data.skipped };
  }

  /** Reads an email with its status and attempts. */
  async get(id) {
    return (await this.request('GET', `/emails/${encodeURIComponent(id)}`)).data;
  }

  /** Stops an email that is still waiting. */
  async cancel(id) {
    await this.request('POST', `/emails/${encodeURIComponent(id)}/cancel`);
  }
}

/** Sends a form message. Safe in a web page: a form key can't do anything else. */
export async function submitForm(formKey, fields, { url, timeout = 30_000, fetch = globalThis.fetch } = {}) {
  let values = fields;
  let body;
  if (typeof HTMLFormElement !== 'undefined' && fields instanceof HTMLFormElement) values = new FormData(fields);
  if (values instanceof FormData) {
    // An empty file field still counts as a file, without a name.
    if ([...values.values()].some((v) => typeof v !== 'string' && v.size > 0)) body = values;
    const all = {};
    for (const [name, value] of values) {
      if (typeof value === 'string') all[name] = name in all ? `${all[name]}, ${value}` : value;
    }
    values = all;
  }
  await call(`${base(url)}/f/${encodeURIComponent(formKey)}`, {
    method: 'POST',
    ...(body ? { body } : { headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(values) }),
    timeout,
    fetch,
  });
}
