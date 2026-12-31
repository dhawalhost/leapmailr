# leapmailr

Send emails through your own providers with [LeapMailr](https://leapmailr.dhawalhost.com). No dependencies. Works in Node 20 or later, Deno, Bun and Cloudflare Workers, and in the browser for forms.

```bash
npm install leapmailr
```

## Send an email

Create an API key in LeapMailr under Settings, API keys, and keep it on your server.

```js
import { LeapMailr } from 'leapmailr';

const mail = new LeapMailr(process.env.LEAPMAILR_KEY);

const { id } = await mail.send({
  to: 'customer@example.com',
  template: 'TEMPLATE_ID',
  data: { name: 'Asha' },
  idempotencyKey: 'order-1234', // the same key never sends twice
});
```

Without a template:

```js
await mail.send({ to: 'customer@example.com', subject: 'Your order', html: '<p>It is on its way.</p>' });
```

You can also set `from`, `replyTo`, `provider`, `sendAt`, `attachments`, `track` and `unsubscribe`.

## Send to many people

```js
const { ids, skipped } = await mail.sendMany({
  template: 'TEMPLATE_ID',
  data: { shop: 'Fern and Kiln' },
  to: [
    { email: 'asha@example.com', data: { name: 'Asha' } },
    { email: 'leo@example.com', data: { name: 'Leo' } },
  ],
});
```

People you can't send to are in `skipped`, with the reason.

## Send a form from a web page

This needs only the form's key, which is safe to publish.

```js
import { submitForm } from 'leapmailr';

form.addEventListener('submit', async (event) => {
  event.preventDefault();
  await submitForm('FORM_KEY', form);
});
```

If the form accepts files, file fields are sent too.

## Read and cancel

These need a key with full access.

```js
const email = await mail.get(id); // email.status, email.attempts
await mail.cancel(id);
const contacts = await mail.request('GET', '/contacts'); // any other part of the API
```

## Errors

A refused request throws a `LeapMailrError` with `message`, `status` and `code`. Lost connections and server errors are tried two more times when that can't send an email twice.

## Your own server

```js
new LeapMailr(key, { url: 'https://mail-api.example.com' });
submitForm('FORM_KEY', form, { url: 'https://mail-api.example.com' });
```
