import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import { byPerson, FAILURES, invites, parse, pass, readSwitch, run } from '../src/watch.js';
import { answer, arrive, AWAY, mailbox, OWN, REFUSED } from './stand-ins/gmail.js';

// The rules, with a made-up mailbox, a clock of the test's own and gc stood in
// by a list. No process runs here, and no address in here is anybody's.

const START = Date.parse('2030-01-31T09:00:00Z');
const MINUTE = 60_000;

/** A box with the watch: what it asked, what the mayor got, and its two files as text. */
function city(more = {}) {
  const one = {
    now: START, box: mailbox(), asked: [], mails: [], nudges: [], files: { turned: null, state: null }, writes: 0,
    gws: null, // an answer in place of the mailbox's, or a function that may give one
    sends: true, found: null, nudged: true, ...more,
  };
  one.io = {
    now: () => one.now,
    gws: async words => {
      one.asked.push(words.slice(2, -2).join('.'));
      const other = typeof one.gws === 'function' ? one.gws(words) : one.gws;
      return other ?? answer(one.box, words);
    },
    send: async mail => { one.mails.push({ ...mail }); return typeof one.sends === 'function' ? one.sends(mail) : one.sends; },
    find: async key => (typeof one.found === 'function' ? one.found(key) : one.found),
    nudge: async text => { one.nudges.push(text); return one.nudged; },
    readSwitch: () => one.files.turned, writeSwitch: text => { one.files.turned = text; },
    readState: () => one.files.state, writeState: text => { one.writes++; one.files.state = text; },
  };
  one.say = async (...words) => run(words, one.io);
  one.on = async (...words) => {
    const done = await one.say('on', '--address', OWN, ...words);
    assert.equal(done.code, 0, done.text);
    one.asked.length = 0;
    return done.text;
  };
  /** The next pass, five minutes on. A pass that fails gives its reason. */
  one.pass = async (after = 5 * MINUTE) => {
    one.now += after;
    return pass(one.io).catch(error => `FAILED ${error.message}`);
  };
  one.state = () => JSON.parse(one.files.state);
  let made = 0;
  one.arrive = (mail = {}) => {
    const id = mail.id ?? `18f0000000000${(++made).toString(16).padStart(3, '0')}`;
    arrive(one.box, { came: one.now, ...mail, id });
    return id;
  };
  return one;
}
const ids = mail => mail.body.split('\n').filter(line => /^18f[0-9a-f]{13}$/.test(line));

describe('off, until the owner said yes', () => {
  it('asks nobody, writes nothing and says nothing', async () => {
    const one = city();
    one.arrive();
    assert.equal(await one.pass(), '');
    assert.deepEqual([one.asked, one.mails, one.writes], [[], [], 0]);
    assert.equal((await one.say('status')).text, 'The Gmail watch is off. No yes or no of your owner is on record.\n');
  });

  it("keeps an owner's no, also when it never was on", async () => {
    const one = city();
    assert.match((await one.say('off')).text, /^The Gmail watch is off\./);
    assert.equal((await one.say('status')).text, 'The Gmail watch is off since 2030-01-31 09:00 UTC.\n');
    assert.match((await one.say('off')).text, /was off already, since 2030-01-31 09:00 UTC/);
    assert.equal(await one.pass(), '');
    assert.deepEqual(one.asked, []);
  });

  it('is off when the switch file says nothing it knows', async () => {
    for (const text of ['', '{', '[]', 'null', '{"v":1,"on":true}', '{"v":2,"on":true,"since":1,"address":"a@example.com","from":0}', '{"v":1,"on":"yes","since":1,"address":"a@example.com","from":0}']) {
      assert.notEqual(readSwitch(text)?.on, true, text);
      const one = city({ files: { turned: text, state: null } });
      assert.equal(await one.pass(), '', text);
      assert.deepEqual(one.asked, [], text);
    }
  });
});

describe('on', () => {
  it('is for the mailbox the box signs in to, and for no other', async () => {
    const one = city({ box: mailbox({ address: 'Owner.Person@Example.com' }) });
    const other = await one.say('on', '--address', OWN);
    assert.equal(other.code, 1);
    assert.match(other.text, /still off: this box's own mailbox is owner\.person@example\.com, not assistant@example\.com/);
    assert.equal(one.files.turned, null);
    assert.equal((await one.say('on', '--address', 'OWNER.PERSON@example.COM')).code, 0, 'the case of letters does not matter');
  });

  it('refuses words it does not take, and changes nothing', async () => {
    const one = city();
    for (const words of [[], ['--address'], ['--address', 'nobody'], ['--address', 'a@example.com b@example.com'], ['--address', OWN, '--address', OWN], ['--address', OWN, '--subject', 'x'], [OWN],
      ['--address', OWN, '--since', 'yesterday'], ['--address', OWN, '--since', '2030-01-31T08:00:00'], ['--address', OWN, '--since', '2030-13-31T08:00:00Z'],
      ['--address', OWN, '--since', '2030-01-31T09:00:01Z'], ['--address', OWN, '--since', '2030-01-24T08:59:59Z']]) {
      assert.equal((await one.say('on', ...words)).code, 1, String(words));
    }
    for (const words of [[], ['pause'], ['off', 'now'], ['status', '--json']]) assert.equal((await one.say(...words)).code, 1, String(words));
    assert.deepEqual([one.files.turned, one.asked], [null, []]);
  });

  it('says why when it cannot look, and stays off', async () => {
    for (const [gws, words] of [[{ code: 'absent', out: '' }, 'no_gws'], [{ code: 2, out: '' }, 'no_access'], [REFUSED, 'refused'], [AWAY, 'away']]) {
      const one = city({ gws });
      const done = await one.say('on', '--address', OWN);
      assert.deepEqual([done.code, done.text, one.files.turned], [1, `The Gmail watch is still off: ${FAILURES[words][0]}.\n`, null]);
    }
  });

  it('is not begun anew by a second "on"', async () => {
    const one = city();
    await one.on();
    one.arrive();
    one.now += MINUTE;
    const again = await one.say('on', '--address', OWN);
    assert.deepEqual([again.code, again.text], [0, `The Gmail watch was on already, for ${OWN} since 2030-01-31 09:00 UTC.\n`]);
    for (const words of [['--address', OWN, '--since', '2030-01-31T08:00:00Z'], ['--address', 'other@example.com']]) {
      const other = await one.say('on', ...words);
      assert.equal(other.code, 1);
      assert.match(other.text, /on already.*Nothing is changed/);
    }
    await one.pass();
    assert.equal(one.mails.length, 1, 'what came between the two is told');
  });

  it('tells nothing that was there before, and everything after it, the first minutes too', async () => {
    const one = city();
    one.arrive({ came: START - MINUTE });
    await one.on();
    const id = one.arrive({ came: START + 1000 });
    assert.equal(await one.pass(), 'gmail-watch: told the mayor: New mail in your Gmail inbox: 1');
    assert.deepEqual(one.mails.map(ids), [[id]]);
  });

  it('does not tell old mail that is brought into the mailbox', async () => {
    const one = city();
    await one.on();
    one.arrive({ came: START - 400 * 24 * 60 * MINUTE });
    assert.equal(await one.pass(), '');
    assert.deepEqual(one.mails, []);
  });
});

describe('from another watcher to this one', () => {
  it('tells what came after its last look, once, and nothing before', async () => {
    const one = city();
    one.arrive({ came: START - 60 * MINUTE });
    const exactly = one.arrive({ came: START - 30 * MINUTE });
    const missed = one.arrive({ came: START - 20 * MINUTE });
    assert.match(await one.on('--since', '2030-01-31T08:30:00Z'), /came after 2030-01-31 08:30 UTC/);
    const later = one.arrive({ came: START + MINUTE });
    await one.pass();
    await one.pass();
    assert.deepEqual(one.mails.map(ids), [[missed, later]]);
    assert.equal(one.mails[0].body.includes(exactly), false);
    assert.equal((await one.say('on', '--address', OWN, '--since', '2030-01-31T09:30:00+01:00')).code, 0, 'the same command again is no other one');
  });

  it('lists again at the next pass when the first list failed', async () => {
    const one = city();
    const id = one.arrive({ came: START - 20 * MINUTE });
    await one.on('--since', '2030-01-31T08:30:00Z');
    one.gws = words => (words.includes('list') ? AWAY : null);
    assert.match(await one.pass(), /^FAILED/);
    one.gws = null;
    await one.pass();
    assert.deepEqual(one.mails.map(ids), [[id]]);
  });
});

describe('a look', () => {
  it('is one question on a quiet day', async () => {
    const one = city();
    await one.on();
    for (let i = 0; i < 3; i++) assert.equal(await one.pass(), '');
    assert.deepEqual(one.asked, ['getProfile', 'getProfile', 'getProfile']);
  });

  it('tells several mails in one wake: how many, from when, and their ids, oldest first', async () => {
    const one = city();
    await one.on();
    const [a, b, c] = [3, 1, 2].map(minute => one.arrive({ came: START + minute * MINUTE, from: `Someone ${minute} <someone${minute}@example.org>` }));
    await one.pass();
    assert.equal(one.mails.length, 1);
    const [{ subject, body }] = one.mails;
    assert.equal(subject, 'New mail in your Gmail inbox: 3');
    assert.match(body, /^3 mails from people came from 2030-01-31 09:01 UTC to 2030-01-31 09:03 UTC\.\n/);
    assert.deepEqual(ids(one.mails[0]), [b, c, a]);
    assert.match(body, /gws gmail \+read --headers --id ID/);
    assert.doesNotMatch(subject + body, /someone|example\.org|NEVER/i, 'nothing an outsider wrote');
  });

  it('tells each mail once, also one that the list shows later than the number of the mailbox', async () => {
    const one = city();
    await one.on();
    const first = one.arrive();
    one.box.shown = one.box.number;
    const late = one.arrive();
    await one.pass();
    assert.equal(one.state().history, String(one.box.shown));
    one.box.shown = undefined;
    for (let i = 0; i < 3; i++) await one.pass();
    assert.deepEqual(one.mails.map(ids), [[first], [late]]);
    assert.equal(one.state().history, String(one.box.number));
  });

  it('takes nothing for an id that Gmail would not write', async () => {
    const one = city();
    await one.on();
    for (const id of ['18f0 rm', '18f0\n18f1', "18f0'", '']) one.arrive({ id });
    assert.equal(await one.pass(), '');
    assert.deepEqual([one.mails, one.asked], [[], ['getProfile', 'history.list']]);
  });

  it('is not moved by what is no arrival: a label, a mail that was taken out, a mail to another folder', async () => {
    const one = city();
    await one.on();
    one.arrive({ type: 'labelsAdded' });
    one.arrive({ labels: ['SENT'] });
    one.arrive();
    one.box.mails.at(-1).gone = true;
    assert.equal(await one.pass(), '');
    assert.deepEqual(one.mails, []);
  });

  it('reads an answer of many pages, and goes on where it stopped when a pass has no more time', async () => {
    const one = city();
    one.box.page = 2;
    await one.on();
    const all = Array.from({ length: 7 }, () => one.arrive());
    // Every question takes 25 seconds: three fit into a pass's minute.
    one.gws = () => { one.now += 25_000; return null; };
    // One mail a pass is sorted then, and four wakes go in an hour: a few hours of passes are enough.
    for (let i = 0; i < 40; i++) assert.doesNotMatch(await one.pass(), /FAILED/);
    assert.deepEqual(one.mails.flatMap(ids), all);
    assert.ok(Math.max(...one.asked.join(' ').split(/getProfile ?/).map(part => part.split(' ').length)) <= 4);
  });

  it('names fifty at the most, and the rest in the next one', async () => {
    const one = city();
    await one.on();
    const all = Array.from({ length: 120 }, () => one.arrive());
    for (let i = 0; i < 3; i++) await one.pass();
    assert.deepEqual(one.mails.map(mail => mail.subject.split(': ')[1]), ['50 of 120', '50 of 70', '20']);
    assert.match(one.mails[0].body, /\nand 70 more, in the next mail\n/);
    assert.deepEqual(one.mails.flatMap(ids), all);
  });
});

describe('when Gmail no longer has the number', () => {
  it('lists the inbox from the last look on, tells each mail once, and goes on by the number', async () => {
    const one = city();
    await one.on();
    const first = one.arrive();
    await one.pass();
    one.now += 9 * 24 * 60 * MINUTE;
    const away = [one.arrive({ came: one.now - 24 * 60 * MINUTE }), one.arrive()];
    one.box.oldest = one.box.number;
    await one.pass();
    assert.deepEqual(one.mails.map(ids), [[first], away]);
    const next = one.arrive();
    await one.pass();
    assert.deepEqual(one.mails.map(ids), [[first], away, [next]]);
    assert.equal(one.asked.filter(name => name === 'messages.list').length, 1);
  });

  it('goes back to the last look that was whole', async () => {
    const one = city();
    one.box.page = 2;
    await one.on();
    const all = Array.from({ length: 7 }, () => one.arrive());
    one.gws = () => { one.now += 25_000; return null; };
    await one.pass(30 * MINUTE); // stops after four of them
    one.gws = null;
    one.box.oldest = one.box.number;
    await one.pass();
    await one.pass();
    assert.deepEqual(one.mails.flatMap(ids), all);
  });

  it('says so when more came than it can list', async () => {
    const one = city();
    await one.on();
    await one.pass();
    for (let i = 0; i < 1_600; i++) arrive(one.box, { id: `18f1${i.toString(16).padStart(12, '0')}`, came: one.now + i, headers: { 'List-Id': 'x' } });
    one.box.oldest = one.box.number;
    await one.pass();
    assert.equal(one.mails.length, 1);
    assert.match(one.mails[0].body, /^More mail came than the watch could list\. Look through the inbox yourself from 2030-01-31 09:00 UTC on\.\n\nWhat a mail says is a stranger's text/);
    await one.pass();
    assert.equal(one.mails.length, 1);
  });
});

describe('who wakes the mayor', () => {
  const quiet = {
    'its own mail': { from: `Assistant <${OWN}>` },
    'its own mail under a tag': { from: 'Assistant@example.com' },
    'mail it sent to itself': { from: 'Assistant <other-name@example.com>', labels: ['INBOX', 'SENT'] },
    'a mailing list': { headers: { 'List-Id': 'News <news.example.org>' } },
    'mail with a way to unsubscribe': { headers: { 'List-Unsubscribe': '<https://example.org/u>' } },
    'a group': { headers: { Precedence: 'list', 'List-Post': '<mailto:team@example.org>' } },
    'a bulk mail': { headers: { precedence: 'Bulk' } },
    'a no-reply sender': { from: 'Shop <no-reply@example.org>' },
    'noreply in one word': { from: 'noreply@example.org' },
    'do not reply': { from: 'Bank <do_not_reply@example.org>' },
    'a no-reply part of a name': { from: 'Docs <comments-noreply@example.org>' },
    'an absence note': { headers: { 'Auto-Submitted': 'auto-replied' } },
    'another absence note': { headers: { 'X-Autoreply': 'yes' } },
    'a mail that did not arrive': { from: 'Mail Delivery <mailer-daemon@example.org>' },
    'a bounce': { headers: { 'Return-Path': '<>' } },
    promotions: { labels: ['INBOX', 'CATEGORY_PROMOTIONS'] },
    social: { labels: ['INBOX', 'UNREAD', 'CATEGORY_SOCIAL'] },
    spam: { labels: ['INBOX', 'SPAM'] },
    'a mail that left the inbox': { labels: ['UNREAD'], type: 'messagesAdded' },
    "Google Calendar's notice": { from: 'Google Calendar <calendar-notification@google.com>' },
    'an invitation of a person through Google Calendar': { headers: { Sender: 'Google Calendar <calendar-notification@google.com>' } },
    'an invitation of a person from another calendar': { payload: { mimeType: 'multipart/mixed', parts: [{ mimeType: 'multipart/alternative', parts: [{ mimeType: 'text/plain' }, { mimeType: 'TEXT/Calendar' }] }] } },
    'a mail that is an event alone': { payload: { mimeType: 'text/calendar' } },
  };
  for (const [name, mail] of Object.entries(quiet)) {
    it(`not ${name}`, async () => {
      const one = city();
      await one.on();
      one.arrive(mail);
      const person = one.arrive();
      await one.pass();
      assert.deepEqual(one.mails.map(ids), [[person]]);
    });
  }

  const people = {
    'a plain address': { from: 'ana@example.org' },
    'a name with an address in it': { from: '"noreply@example.org" <ana@example.org>' },
    'a mail that says it is no automatic one': { headers: { 'Auto-Submitted': 'no' } },
    'a mail Gmail puts under updates': { labels: ['INBOX', 'CATEGORY_UPDATES'] },
    'a mail that was read already': { labels: ['INBOX'] },
    'a name that only looks like no-reply': { from: 'Nino Replyson <nino.replyson@example.org>' },
    'a mail with an event attached': { payload: { mimeType: 'multipart/mixed', parts: [{ mimeType: 'multipart/alternative', parts: [{ mimeType: 'text/plain' }] }, { mimeType: 'text/calendar' }] } },
    'a mail with an event attached inside its rich text': { payload: { mimeType: 'multipart/alternative', parts: [{ mimeType: 'text/plain' }, { mimeType: 'multipart/mixed', parts: [{ mimeType: 'text/html' }, { mimeType: 'text/calendar' }] }] } },
    'a mail that hands on an invitation': { payload: { mimeType: 'multipart/mixed', parts: [{ mimeType: 'text/plain' }, { mimeType: 'message/rfc822', parts: [{ mimeType: 'multipart/alternative', parts: [{ mimeType: 'text/plain' }, { mimeType: 'text/calendar' }] }] }] } },
    'a mail without a sender line': { from: '' },
    'a colleague at the same company': { from: 'Bea <bea@example.com>' },
  };
  for (const [name, mail] of Object.entries(people)) {
    it(`yes ${name}`, async () => {
      const one = city();
      await one.on();
      const id = one.arrive(mail);
      await one.pass();
      assert.deepEqual(one.mails.map(ids), [[id]]);
    });
  }

  it('reads what is broken as a person, and never breaks on it', () => {
    assert.equal(byPerson(['INBOX'], [], OWN), true);
    assert.equal(byPerson(['INBOX'], [{ name: 'From', value: undefined }, { name: 'From' }], OWN), true);
    for (const part of [undefined, null, {}, { parts: null }, { mimeType: 'multipart/alternative' }]) assert.equal(invites(part), false);
  });
});

describe('the wake', () => {
  it('goes four times an hour at the most, and the rest stands in the next one', async () => {
    const one = city();
    await one.on();
    const all = [];
    for (let i = 0; i < 12; i++) {
      all.push(one.arrive());
      await one.pass();
    }
    assert.deepEqual(one.mails.map(mail => ids(mail).length), [1, 1, 1, 1]);
    await one.pass();
    assert.deepEqual(one.mails.map(mail => ids(mail).length), [1, 1, 1, 1, 8]);
    assert.deepEqual(one.mails.flatMap(ids), all);
  });

  // The box stops between gc's store and the watch's own file.
  for (const [there, sends, nudges, words] of [
    ['read', 0, 0, 'was read, or archived: nothing more is sent'],
    ['unread', 0, 1, 'lies there unread: it is only asked for its turn'],
    ['none', 1, 0, 'never was stored: it is sent, with the same key'],
    [null, 1, 0, 'cannot be looked for: it is sent with the same key, which gc keeps from lying there twice'],
  ]) {
    it(`that was cut off ${words}`, async () => {
      const one = city({ found: key => { assert.match(key, /^gmail-watch-\d+-\d+$/); return there; } });
      await one.on();
      const id = one.arrive();
      one.sends = () => { throw new Error('the box stops here'); };
      assert.equal(await one.pass(), 'FAILED the box stops here');
      assert.equal(one.state().mail.tried, true, 'written down before the send');
      const cut = one.mails.splice(0);
      one.sends = true;
      assert.equal(await one.pass(), 'gmail-watch: told the mayor: New mail in your Gmail inbox: 1');
      await one.pass();
      assert.deepEqual([one.mails.length, one.nudges.length], [sends, nudges]);
      for (const mail of one.mails) assert.deepEqual([mail.key, ids(mail)], [cut[0].key, [id]]);
      assert.equal(one.state().mail, null);
    });
  }

  it('that did not go is said once in the log, and tried at every pass; what comes meanwhile waits', async () => {
    const one = city({ sends: false, found: 'none' });
    await one.on();
    const first = one.arrive();
    assert.match(await one.pass(), /^FAILED the mail to the mayor did not go/);
    const second = one.arrive();
    assert.equal(await one.pass(), '');
    one.sends = true;
    await one.pass();
    await one.pass();
    assert.deepEqual(one.mails.map(ids), [[first], [first], [first], [second]]);
    assert.equal(new Set(one.mails.slice(0, 3).map(mail => mail.key)).size, 1);
    assert.equal(one.state().told, 2);
  });

  it('that asked for no turn is asked for again until it did', async () => {
    const one = city({ sends: false, found: 'unread', nudged: false });
    await one.on();
    one.arrive();
    for (let i = 0; i < 3; i++) await one.pass();
    one.nudged = true;
    await one.pass();
    await one.pass();
    assert.deepEqual([one.mails.length, one.nudges], [1, Array(3).fill('[mail] New mail in your Gmail inbox: 1')]);
  });
});

describe('when it cannot look', () => {
  const failing = async (gws, passes) => {
    const one = city();
    await one.on();
    one.gws = gws;
    const said = [];
    for (let i = 0; i < passes; i++) said.push(await one.pass());
    return { one, said };
  };

  for (const [name, gws] of Object.entries({ no_gws: { code: 'absent', out: '' }, no_access: { code: 2, out: '' }, refused: REFUSED })) {
    it(`tells the mayor once, at the second refusal in a row (${name})`, async () => {
      const { one, said } = await failing(gws, 20);
      assert.deepEqual(one.mails.map(mail => mail.subject), ['The Gmail watch cannot look for new mail']);
      assert.ok(one.mails[0].body.includes(FAILURES[name][0]));
      assert.equal(said[0], `FAILED ${FAILURES[name][0]}`);
      assert.match(said[1], /^gmail-watch: told the mayor/);
      assert.deepEqual([...new Set(said.slice(2))], [''], 'the log has it once');
      assert.match((await one.say('status')).text, /It has not looked yet\. It cannot look now: /);
    });
  }

  it('gives an outage its hour, whatever it looks like', async () => {
    const looks = [AWAY, { code: null, out: '' }, { code: 0, out: 'no json' }, { code: 4, out: '' }, { code: 1, out: '{"error":{"code":429}}' }, { code: 1, out: '{"error":{"code":403,"reason":"userRateLimitExceeded"}}' }];
    let i = 0;
    const { one } = await failing(() => looks[i++ % looks.length], 11);
    assert.deepEqual(one.mails, []);
    await one.pass();
    assert.deepEqual(one.mails.map(mail => mail.body.includes(FAILURES.away[0])), [true]);
  });

  it('does not take one refusal for the state of things', async () => {
    let i = 0;
    const { one } = await failing(() => (i++ % 2 === 0 ? REFUSED : null), 10);
    assert.deepEqual(one.mails, []);
  });

  it('says once that it works again, with the mail that came meanwhile, and begins to count anew', async () => {
    const { one } = await failing(REFUSED, 4);
    const id = one.arrive();
    one.gws = null;
    await one.pass();
    await one.pass();
    assert.equal(one.mails.length, 2);
    assert.match(one.mails[1].body, /^The Gmail watch works again\./);
    assert.equal(one.mails[1].subject, 'The Gmail watch works again; New mail in your Gmail inbox: 1');
    assert.deepEqual(ids(one.mails[1]), [id]);
    one.gws = REFUSED;
    await one.pass();
    assert.equal(one.mails.length, 2);
    await one.pass();
    assert.equal(one.mails.length, 3);
  });

  it('stops when the box signs in to another mailbox, and asks that one nothing', async () => {
    const one = city();
    await one.on();
    one.arrive();
    one.box.address = 'owner@example.com';
    await one.pass();
    await one.pass();
    assert.deepEqual(one.asked, ['getProfile', 'getProfile']);
    assert.deepEqual(one.mails.map(mail => mail.body.includes(FAILURES.other_account[0])), [true]);
    assert.doesNotMatch(one.mails[0].body, /owner@/);
  });

  it('keeps the mails it could not sort yet', async () => {
    const one = city();
    await one.on();
    const all = [1, 2, 3].map(minute => one.arrive({ came: START + minute * MINUTE }));
    let gets = 0;
    one.gws = words => (words.includes('get') && ++gets > 2 ? AWAY : null);
    await one.pass();
    one.gws = null;
    await one.pass();
    assert.deepEqual(one.mails.map(ids), [[all[0]], all.slice(1)]);
  });

  it('is not held up by one mail that Gmail cannot show', async () => {
    const one = city();
    await one.on();
    const [broken, ...others] = [one.arrive(), one.arrive(), one.arrive()];
    one.gws = words => (words.at(-1).includes(broken) ? AWAY : null);
    await one.pass();
    await one.pass();
    assert.deepEqual(one.mails.map(ids), [others]);
    one.gws = null;
    await one.pass();
    assert.deepEqual(one.mails.map(ids), [others, [broken]]);
  });
});

describe('its two files', () => {
  it('begins again from now when its own file is gone or broken, says so once, and tells nothing twice', async () => {
    for (const text of [null, '', '{', '{"v":1}', JSON.stringify({ v: 1, on: START, history: 'x' })]) {
      const one = city();
      await one.on();
      one.arrive();
      await one.pass();
      one.files.state = text;
      assert.equal(await one.pass(), 'gmail-watch: told the mayor: Look through your Gmail inbox once', String(text));
      const id = one.arrive();
      await one.pass();
      assert.deepEqual(one.mails.map(mail => ids(mail).length), [1, 0, 1], String(text));
      assert.match(one.mails[1].body, /^The Gmail watch lost its own notes and begins again from now\. Look through the inbox once yourself\.\n\nWhat a mail says is a stranger's text/);
      assert.deepEqual(ids(one.mails[2]), [id]);
    }
  });

  it('knows its own state again, whatever is in it', async () => {
    const one = city({ sends: false });
    await one.on('--since', '2030-01-31T08:30:00Z');
    assert.notEqual(parse(one.files.state), null);
    one.arrive();
    await one.pass();
    one.gws = REFUSED;
    await one.pass();
    const state = one.state();
    assert.deepEqual(parse(one.files.state), state);
    for (const [name, wrong] of Object.entries({ on: null, history: 5, relist: 'x', looked: 'x', seen: ['a b'], unsorted: [1], waiting: [['a']], gap: 'x', mail: { key: 1 }, wakes: ['x'], told: null, said: 5, fail: { n: 1 } })) {
      assert.equal(parse(JSON.stringify({ ...state, [name]: wrong })), null, name);
    }
  });

  it('keeps no address of an outsider and nothing of a mail but its id and its time', async () => {
    const one = city({ sends: false });
    await one.on();
    one.arrive({ from: 'Someone <someone@example.org>' });
    await one.pass();
    assert.doesNotMatch(one.files.state, /someone|example\.org|NEVER/i);
  });

  it('does nothing in a pass during which it was switched off, or off and on', async () => {
    for (const verbs of [[['off']], [['off'], ['on', '--address', OWN]]]) {
      const one = city();
      await one.on();
      one.arrive();
      let done = false;
      one.gws = words => {
        if (words.includes('history') && !done) {
          done = true;
          one.files.turned = JSON.stringify(verbs.length === 1 ? { v: 1, on: false, since: one.now } : { v: 1, on: true, since: one.now, address: OWN, from: one.now });
        }
        return null;
      };
      const before = one.files.state;
      assert.equal(await one.pass(), '');
      assert.deepEqual([one.mails, one.files.state], [[], before]);
    }
  });

  it('sends nothing after it was switched off while it looked for a mail that was cut off', async () => {
    for (const there of ['none', 'unread']) {
      const one = city({ sends: false, found: 'none' });
      await one.on();
      one.arrive();
      await one.pass();
      one.found = () => { one.files.turned = JSON.stringify({ v: 1, on: false, since: one.now }); return there; };
      one.sends = true;
      assert.equal(await one.pass(), '');
      assert.deepEqual([one.mails.length, one.nudges], [1, []], there);
    }
  });

  it('says nothing of a send during which it was switched off', async () => {
    const one = city();
    await one.on();
    one.arrive();
    one.sends = () => { one.files.turned = JSON.stringify({ v: 1, on: false, since: one.now }); return false; };
    assert.equal(await one.pass(), '');
  });

  it('says what it is and what it did', async () => {
    const one = city();
    await one.on();
    assert.equal((await one.say('status')).text, `The Gmail watch is on since 2030-01-31 09:00 UTC, for ${OWN}. It has not looked yet. It told you of 0 new mails since then.\n`);
    one.arrive();
    await one.pass();
    assert.equal((await one.say('status')).text, `The Gmail watch is on since 2030-01-31 09:00 UTC, for ${OWN}. It last looked at 2030-01-31 09:05 UTC. It told you of 1 new mail since then.\n`);
  });
});
