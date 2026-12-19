// Run with Node from this checkout. Both servers listen on loopback.
// Exercise the actual client timer in addition to the fast fake-clock tests.
import assert from 'node:assert/strict';
import { rig, sleep, waitFor } from '../../../whatsapp/adapter/test/fakes.js';

for (const messageReceipts of [false, true]) {
  const r = await rig({ extra: { WHATSAPP_GC_POST_TIMEOUT_MS: '30000', WHATSAPP_POLL_MS: '500' } });
  const start = Date.now();
  const epoch = r.clock.now();
  const timer = setInterval(() => r.clock.set(epoch + Date.now() - start), 100);
  try {
    r.gc.messageReceipts = messageReceipts;
    r.gc.sessionListDelayMs = 16000;
    const messages = ['example-one', 'example-two', 'example-three', 'example-four'];
    r.gc.policy = (id) => id === messages[0] ? { replyAfter: sleep(31000), logPaste: !messageReceipts } : {};
    const ids = messages.map((id) => r.gw.addText('example-owner', id, 'fixture'));
    const child = r.start();
    await waitFor(() => ids.every((id) => r.gw.acked.has(id)), { timeoutMs: 50000, what: 'four acks' });
    assert.match(child.log(), /deadline 30000ms/);
    assert.equal(r.gc.posts[0].answered, true);
    assert.equal(r.gc.requests.filter((q) => q.route === 'GET /sessions').length, 0);
    assert.deepEqual(r.gc.posts.map((p) => p.pmid), messages);
    assert.deepEqual(r.gc.pastes.map((p) => p.pmid), messages);
    assert.equal(r.deadLetters().length, 0);
    const fourthMs = r.gc.posts[3].at - epoch;
    assert.ok(fourthMs < 10000);
    console.log({ messageReceipts, fourthMs, allAcknowledgedMs: Date.now() - start });
  } finally {
    clearInterval(timer);
    await r.close();
  }
}
