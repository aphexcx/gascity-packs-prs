// What a line of the owner's says (src/owner-words.js). The cases on closing, on
// names and on a sentence that stands alone are the linked road's own
// (whatsapp-web-kit, wwk/tests/test_door_words.py), so that one owner writes the
// same words on both roads.

import assert from 'node:assert/strict';
import { test } from 'node:test';

import { accountKey, alone, closes, exampleOf, figureSaid, named, numbers, speaksOf, spellings, takesBack, unsaysYes, withCountry } from '../src/owner-words.js';

const WHOLE = '12025550123';
const said = (line) => figureSaid(alone(line));

test('what closes the door: the words anywhere in a line, or "stop everything" alone in one', () => {
  for (const text of ['Close the door', 'please close the door now!', 'FECHE A PORTA', 'cierra la puerta por favor', 'close the door\nI\'ll answer them myself',
    'Enough for today\nclose the door', 'please close\nthe door', 'stop everything', 'Pare tudo!', 'pare com tudo, por favor', 'thanks\nplease stop everything', 'Pare tudo aqui', 'stop everything here', 'Para todo aquí, por favor', 'clo​se the door']) {
    assert.equal(closes(text), true, text);
  }
});

test('what does not close it', () => {
  for (const text of ['is the door still open?', 'para tudo', 'para todo', 'stop everything?', 'stop everything here?', 'stop everything you do on the report', 'open the door', 'the door', '']) {
    assert.equal(closes(text), false, text);
  }
});

test('whom a line names', () => {
  for (const [word, line, want] of [
    ['keep', 'keep 1234', ['1234']], ['keep', 'Please keep p-1234!', ['1234']], ['keep', 'Keep the chats 1234, 5678 and 91011 please', ['1234', '5678', '91011']],
    ['keep', 'I\'ll keep 1234 myself', ['1234']], ['keep', 'fico com o 1234', ['1234']], ['keep', 'Me quedo con el 1234.', ['1234']],
    // Pieces with a gap between them are one number, for a local one is written so.
    ['keep', 'keep 1234 5678', ['12345678']], ['keep', 'fico com 98765 0123', ['987650123']], ['keep', 'keep +1 202 555-0123', [WHOLE]],
    ['allow', 'permite 1234', ['1234']], ['allow', 'allow 1234', ['1234']], ['allow', 'allow +55 11 98765-0123', ['5511987650123']],
    ['back', 'give back p-1234 and p-5678', ['1234', '5678']], ['back', 'Devolvo o 1234', ['1234']], ['back', 'devuelvo 1234 y 5678', ['1234', '5678']],
    ['back', 'give back 98765 0123', ['987650123']],
    // Somebody whose number Meta does not give is named by signs of Meta's id.
    ['keep', 'keep p-aB9z', ['aB9z']], ['back', 'Give back P-aB9z', ['aB9z']],
  ]) assert.deepEqual([...named(word, line)].sort(), [...want].sort(), line);
});

test('what names nobody', () => {
  for (const line of ['keep', 'keep 123', 'keep it up 1234', 'do not keep 1234', 'keep 1234 or not?', 'what is give back 1234', 'give back 1234 when I say so',
    'give 1234 back', 'allow 1234 never', '1234', '', 'keep the change', 'keep calm', 'keep the door',
    // A whole number and four digits more: two people, and nobody can tell where the second begins.
    'keep +1 202 555 0123 5678', 'keep +34 612 345 678 1234', 'keep +55 11 98765 0123 5678']) {
    for (const word of ['keep', 'back', 'allow']) assert.deepEqual([...named(word, line)], [], `${word}: ${line}`);
  }
});

test('a sentence that stands alone', () => {
  for (const line of ['give back 0123', 'Give back 0123.', ' please give back 0123 ', 'Hi Clara, give back 0123, please.', '“Give back 0123”', 'ok give back 0123',
    'Ok. Give back 0123', 'Bom dia. Give back 0123', 'gi​ve back 0123']) assert.equal(alone(line), 'give back 0123', line);
  for (const line of ['give back 0123?', 'give back 0123 \u{1F44E}', '❌ give back 0123', 'give back 0123!', 'never\ngive back 0123', 'give back 0123\n?', '', 'give back\n0123']) {
    assert.equal(alone(line), '', line);
  }
  for (const line of ['ok no, give back 0123', 'Ok stop, give back 0123', 'okay nope, give back 0123', 'Hi no, give back 0123', 'Hello wait, give back 0123']) {
    assert.notEqual(alone(line), 'give back 0123', line);
  }
});

test('a number is what stands together', () => {
  for (const [text, want] of [
    ['no, I\'ll call 0123 at 3pm', ['0123']], ['no, leave 0123 with me. I\'ll call 5678.', ['0123', '5678']], ['0123\n5678', ['0123', '5678']],
    ['0123, 5678; 9012', ['0123', '5678', '9012']], ['0123. 5678', ['0123', '5678']], ['+1 202 555-0123.', [WHOLE]], ['+1 (202) 555.0123 at 3pm', [WHOLE]],
    ['+1 202 555‑0123', [WHOLE]], ['at 10:05 or 123', []],
  ]) {
    assert.deepEqual([...numbers(text)].sort(), [...want].sort(), text);
  }
});

test('what takes a word on somebody back is read widely', () => {
  assert.deepEqual([...speaksOf('no, leave P-aB9z and 1234')].sort(), ['1234', 'aB9z']);
  assert.ok(speaksOf('no, +1 202 555 0123 5678 stay with me').has('5678'));
});

test('a number with its country code is one with a + before it', () => {
  for (const [text, want] of [['keep +1 202 555-0123', [WHOLE]], ['keep 202 555-0123', []], ['fico com +55 (11) 98765-0123 e 1234', ['5511987650123']], ['keep +12025550123 5678', [WHOLE]], ['keep +55 11 98765 0123', ['5511987650123']], ['keep +5511987650 123', ['5511987650123']], ['keep +1234', []], ['keep +1 202 555 0123 5678', []]]) {
    assert.deepEqual([...withCountry(text)], want, text);
  }
});

test('one person in every spelling of a number', () => {
  assert.equal(accountKey('5511987650123'), '551187650123');
  assert.equal(accountKey('551187650123'), '551187650123');
  for (const other of ['551133330123', '5511933330123', '12025550123', '4915112345678']) assert.equal(accountKey(other), other);
  assert.deepEqual(spellings('5511987650123').sort(), ['551187650123', '5511987650123'].sort());
  assert.deepEqual(spellings('551187650123').sort(), ['551187650123', '5511987650123'].sort());
  assert.deepEqual(spellings('12025550123'), ['12025550123']);
});

test('a figure is a whole sentence, in three languages', () => {
  for (const [line, name, n] of [
    ['5 lines', 'lines', 5], ['send 5 lines', 'lines', 5], ['1 message', 'lines', 1], ['5 lines per person', 'lines', 5], ['no máximo 4 mensagens', 'lines', 4], ['hasta 4 mensajes', 'lines', 4],
    ['800 answers a day', 'day', 800], ['Please make it 1,000 answers a day.', 'day', 1000], ['Hi Clara, 60 replies per day, please.', 'day', 60], ['“60 answers a day”', 'day', 60],
    ['no more than 60 answers a day', 'day', 60], ['1.000 respostas por dia', 'day', 1000], ['não mais de 60 respostas por dia', 'day', 60], ['hasta 60 respuestas al día', 'day', 60], ['0 answers a day', 'day', 0],
    ['no limit of answers', 'day', null], ['No limit of answers a day.', 'day', null], ['sem limite de respostas', 'day', null], ['sin límite de respuestas al día', 'day', null],
    ['give back after 3 quiet days', 'quiet-days', 3], ['3 quiet days', 'quiet-days', 3], ['devolva depois de 3 dias sem mensagens', 'quiet-days', 3], ['devuelve después de 5 días sin mensajes', 'quiet-days', 5],
    ['no quiet days', 'quiet-days', null], ['sem dias quietos', 'quiet-days', null], ['sin días tranquilos', 'quiet-days', null],
  ]) assert.deepEqual(said(line), { name, n }, line);
});

test('what is no word for a figure', () => {
  for (const line of ['60', 'can you do 60 answers a day?', 'do not send 60 answers a day', '60 answers a day\nno, leave it', 'no, 60 answers a day is too many', 'can\'t do 60 answers a day',
    '60 answers a day? \u{1F914}', '$60 a day', 'At 10:05 messages arrived', 'no limit', 'answer everybody', '60 answers a day, 5 lines', '60 answers a day \u{1F44E}', '60 a day', '1.5 answers a day', '3 days', 'quiet days']) {
    assert.equal(said(line), null, line);
  }
});

test('the sentence that is printed for a figure is one that counts', () => {
  for (const [name, n] of [['lines', 5], ['day', 800], ['day', null], ['quiet-days', 3], ['quiet-days', null]]) assert.deepEqual(said(exampleOf(name, n)), { name, n });
});

test('a line that takes a figure back: it names a figure, a limit or a no', () => {
  for (const [name, text] of [['day', 'no, 60 answers a day is too many'], ['day', 'fewer answers, 5 at most'], ['day', 'no limit then'], ['lines', '2 lines are enough, I think'], ['quiet-days', 'make it 4 days'], ['quiet-days', 'no quiet days please, or maybe'],
    ['day', 'No, keep it at 500 a day'], ['day', 'keep it at five hundred'], ['day', '500'], ['day', 'R$500 no máximo'], ['day', 'keep 1000'], ['day', '60 answers a day'], ['day', 'Don\u2019t'], ['day', 'wait'], ['day', 'leave it as it was'], ['day', 'too many answers'],
    ['day', '\u{1F44E}'], ['day', 'close the door'],
    ['day', 'Não, deixa em 500 por dia'], ['day', 'melhor quinhentas'], ['day', 'não'], ['day', 'volta ao limite'], ['day', 'espera'], ['day', 'menos respostas'],
    ['day', 'No, déjalo en 500 al día'], ['day', 'mejor quinientas'], ['day', 'con tope'], ['day', 'vuelve a como estaba antes'], ['day', 'menos respuestas'],
  ]) assert.equal(takesBack(name, text), true, text);
  for (const [name, text] of [['day', 'thanks'], ['day', '5 lines'], ['lines', '60 answers a day'], ['lines', 'which lines?'], ['quiet-days', '5 lines'], ['day', 'ok, obrigado'], ['day', 'gracias'], ['day', 'yes please'],
    ['day', 'give back 1234'], ['day', 'allow 1234'], ['day', 'A2B3']]) assert.equal(takesBack(name, text), false, text);
});

test('a line that takes the yes to the door back', () => {
  // As the whole line, or as its beginning.
  for (const text of ['no', 'No, don\u2019t open', 'Don\u2019t open', 'Wait!', 'stop', 'cancel', 'not yet', 'not now, please', 'hold on', 'Hang on a second', 'one moment', 'later', 'never mind', 'close it', 'pause', 'please wait',
    'não', 'Não, espera', 'espera', 'peraí', 'calma', 'aguarda', 'segura aí', 'agora não', 'ainda não', 'depois', 'desisto', 'cancela', 'fecha isso',
    'un momento', 'ahora no', 'todavía no', 'luego', 'ciérralo', 'detente', 'pausa', 'close the door', 'pare tudo aqui', '\u{1F44E}', '[reaction \u{1F44E} to wamid.1]', 'ok\nno, wait']) {
    assert.equal(unsaysYes(text), true, text);
  }
  for (const text of ['A2B3', 'thanks', 'obrigado', 'gracias', 'ok', 'ok, tomorrow I am away', 'see you at 3', 'amanhã viajo', 'give back 1234', 'allow 1234', '5 lines', 'no limit of answers', 'no quiet days',
    'keep 1234', 'fico com 1234', 'keep 1234\nkeep 5678', 'Hello\nkeep 5678', 'Please keep p-1234!', 'keep +1 202 555\u20110123',
    // What the Dynasty number's adapter writes for a photo, a place, an album and a thumb up.
    '[1 WhatsApp file attached]\n  1. wamid.2-image.jpg (image/jpeg) saved to /x/no/wamid.2-image.jpg; Read that path to view it', '[1 WhatsApp file attached]\n  1. image not saved: too large',
    '[location 1.5, 2.5]', '[album: media usually follows; it may not arrive]', '[reaction \u{1F44D} to wamid.2]']) assert.equal(unsaysYes(text), false, text);
});
