export interface Person {
  email: string;
  name?: string;
}

export interface Options {
  /** Your own server. The hosted LeapMailr if you leave it out. */
  url?: string;
  /** In milliseconds. 30 seconds if you leave it out. */
  timeout?: number;
  fetch?: typeof globalThis.fetch;
}

interface Shared {
  /** Replaces the template's subject. Required without a template. */
  subject?: string;
  /** An address you can send from. The provider's own if you leave it out. */
  from?: string | Person;
  /** The ID of the provider to use. Your main one if you leave it out. */
  provider?: string;
  /** When to send it. Straight away if you leave it out. */
  sendAt?: Date | string;
  /** Record opens and clicks. */
  track?: boolean;
  /** Add an unsubscribe button in mail apps. On by default in sendMany. */
  unsubscribe?: boolean;
}

export interface Attachment {
  filename: string;
  /** Bytes, or text that is already base64. */
  content: Uint8Array | ArrayBuffer | Blob | string;
  type?: string;
}

interface One extends Shared {
  to: string | Person;
  replyTo?: string;
  attachments?: Attachment[];
  /** Your own name for this email, such as order-1234. The same one never sends twice. */
  idempotencyKey?: string;
}

interface WithTemplate {
  /** The template's ID. */
  template: string;
  /** Values for its variables. */
  data?: Record<string, unknown>;
  html?: never;
  text?: never;
}

interface OwnContent {
  template?: never;
  data?: never;
  subject: string;
  html?: string;
  text?: string;
}

export type Email = One & (WithTemplate | OwnContent);

export interface ManyEmails extends Shared {
  template: string;
  /** Values that are the same for everyone. */
  data?: Record<string, unknown>;
  /** Up to 1,000 people. */
  to: Array<string | (Person & { data?: Record<string, unknown> })>;
}

export type Status =
  | 'queued' | 'scheduled' | 'sending' | 'retrying' | 'sent' | 'delivered' | 'opened' | 'clicked'
  | 'bounced' | 'failed' | 'unconfirmed' | 'canceled';

export interface SentEmail {
  id: string;
  status: Status;
  to_email: string;
  subject: string;
  error_message?: string;
  sent_at: string | null;
  created_at: string;
  attempts?: Array<{ attempt: number; provider: string; service_name: string; outcome: string; error?: string; created_at: string }>;
}

export class LeapMailr {
  constructor(key: string, options?: Options);
  /** Puts one email on the queue. */
  send(email: Email): Promise<{ id: string; status: Status }>;
  /** Sends a template to up to 1,000 people, each with their own values. */
  sendMany(email: ManyEmails): Promise<{ batchId: string; ids: string[]; skipped: Array<{ email: string; reason: string }> }>;
  /** Reads an email with its status and attempts. Needs a key with full access. */
  get(id: string): Promise<SentEmail>;
  /** Stops an email that is still waiting. Needs a key with full access. */
  cancel(id: string): Promise<void>;
  /** Calls any other part of the API, such as `request('GET', '/contacts')`. */
  request<T = unknown>(method: string, path: string, body?: unknown, options?: { headers?: Record<string, string>; repeat?: boolean }): Promise<T>;
}

/** Sends a form message. Safe in a web page: a form key can't do anything else. */
export function submitForm(formKey: string, fields: HTMLFormElement | FormData | Record<string, unknown>, options?: Options): Promise<void>;

/** What the API said when it refused a request. */
export class LeapMailrError extends Error {
  /** The HTTP status, or 0 if there was no answer. */
  status: number;
  code?: string;
}
