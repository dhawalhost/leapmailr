// Hands emails that Cloudflare receives to LeapMailr. See "Reply from the
// inbox" in the README.
const TOO_LARGE = 14 * 1024 * 1024;

export default {
  async email(message, env) {
    if (message.rawSize > TOO_LARGE) {
      message.setReject('This email is too large');
      return;
    }
    const response = await fetch(`${env.LEAPMAILR_URL}/api/v1/inbound`, {
      method: 'POST',
      headers: {
        Authorization: `Bearer ${env.INBOUND_SECRET}`,
        'Content-Type': 'message/rfc822',
        'X-Envelope-To': message.to,
      },
      body: await new Response(message.raw).arrayBuffer(),
    });
    if (response.ok) return;
    if (response.status === 404 || response.status === 400) {
      message.setReject('This conversation does not exist any more');
      return;
    }
    // Cloudflare answers with a temporary error, and the sender tries again.
    throw new Error(`LeapMailr answered ${response.status}`);
  },
};
