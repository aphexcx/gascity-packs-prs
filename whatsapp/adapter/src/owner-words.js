// owner-words.js — what a line of the owner's says about the door of a clients'
// line, in English, Portuguese and Spanish. It only reads words; owner.js acts.
//
// The words and the way they are read are the linked road's (whatsapp-web-kit,
// wwk/bin/door.py), so that one owner writes the same on both roads:
//   - what shuts is read widely: "close the door" anywhere in a message,
//     "stop everything" and "keep 1234" as a line of their own;
//   - what opens or gives back counts only as the whole message, one sentence
//     with "please", a greeting and a full stop round it or not (alone).

// Signs that show nothing: they could stand inside a word.
const UNSEEN = /[\u00ad\u200b-\u200f\u202a-\u202e\u2060-\u2069\ufeff]/g;

// Without accents, and in small letters.
const bare = (s) => String(s ?? '').replace(UNSEEN, '').normalize('NFKD').replace(/\p{M}/gu, '');
const folded = (s) => bare(s).toLowerCase();
// The words alone, one space between two.
const plain = (s) => (folded(String(s ?? '').replace(/['\u2019]/g, '')).match(/[\p{L}\p{N}]+/gu) ?? []).join(' ');

const GREETING = /^(?:ok|okay|(?:hi|hello|hey|good (?:morning|afternoon|evening)|oi|ola|bom dia|boa (?:tarde|noite)|hola|buenas(?: (?:tardes|noches))?|buenos dias)(?: (?!(?:no|not|nao|dont|never|nunca|wait|nor)\b)[a-z]{2,20}(?=,))?)[,.]? /i;
const ASKED = /^(?:please|pls|por favor),? |,? (?:please|pls|por favor)$/i;

// The one sentence of a message of one line; '' for more than one line, and for
// one with any other sign in it: a question mark, a picture, a currency.
// polite false: "please" and a greeting are words like any other. In small letters;
// sentenceOf leaves them as they are, for the signs of an id are told apart by them.
export function sentenceOf(text, polite = true) {
  if (String(text).trim().includes('\n')) return '';
  let s = bare(text).replace(/["'`\u00ab\u00bb\u2018-\u201f]/g, '').split(/\s+/).filter(Boolean).join(' ');
  s = /^[a-z0-9 .,+()-]*$/i.test(s) ? s.replace(/[ .]+$/, '') : '';
  return polite ? s.replace(GREETING, '').replace(ASKED, '').replace(ASKED, '') : s;
}
export const alone = (text, polite) => sentenceOf(text, polite).toLowerCase();

// --- closing -------------------------------------------------------------------

const CLOSE = /\b(?:close the door|close that door|close this door|shut the door|feche a porta|fecha a porta|fechar a porta|cierra la puerta|cierre la puerta|cerrar la puerta)\b/;
// Only as a whole line: inside a sentence they speak of other work. "Para tudo"
// is none, for it means "for everything" too.
const HALT = new Set(['pare tudo', 'pare tudo aqui', 'pare com tudo', 'stop everything', 'stop everything here', 'para todo aqui']);
const POLITE = /^(?:(?:please|pls|por favor) )+|(?: (?:please|pls|por favor))+$/g;

export const closes = (text) => CLOSE.test(plain(text))
  || String(text).split('\n').some((line) => !line.includes('?') && HALT.has(plain(line).replace(POLITE, '')));

// --- whom a line names -----------------------------------------------------------

// Digits with nothing but spaces and a phone number's signs between them.
const NUMBER = /\+?\d(?:(?:(?!\. )[ ()./\u2010-\u2015\u2212-])*\d)*/g;
// Somebody whose number Meta does not give is called by signs of Meta's id.
const BY_ID = /\bp-(?=[a-z0-9]*[a-z])[a-z0-9]{4,}/gi;
const FILL = '(?: (?:p|and|e|y|the|chat|chats|number|numbers|numero|numeros|conversa|conversas|o|a|os|as|el|la|los|las))*';
const sentence = (words) => new RegExp(`^(?:(?:please|ok|por favor) )*(?:${words})(?:${FILL} (?:\\d+|p (?=[a-z0-9]{4})[a-z0-9]*[a-z][a-z0-9]*))+(?: (?:please|por favor|for me|myself))*$`);
const SAYS = {
  keep: sentence('keep|i keep|ill keep|fico com|eu fico com|me quedo con|yo me quedo con'),
  back: sentence('give back|i give back|devolvo|eu devolvo|devuelvo|te devuelvo'),
  allow: sentence('allow|i allow|libero|eu libero|libera|libere|permito|yo permito|permite|permita'),
};

// A number with its country code, written with gaps, and then more digits than a number
// has: it is two of them, and nobody can tell where the second one begins.
export const isTwo = (x) => /^\+\d+\D/.test(x) && x.replace(/\D/g, '').length >= 14;

// Each number as it is written. Behind a whole one that stands without a gap, four
// digits or more are somebody else's.
function written(text) {
  return (text.match(NUMBER) ?? []).flatMap((x) => {
    const [, first, rest] = /^(\+?\d{10,15}) +((?:\D*\d){4}.*)$/.exec(x) ?? [];
    return first ? [first, ...written(rest)] : isTwo(x) ? [] : [x];
  });
}

// The numbers in a text, each as its digits, four at least: what stands together
// is ONE number, and never known by its pieces: "98765 0123" is how a local one is
// written. wide, for what only takes a word back: groups of four or more with only a
// space between them can be several people too.
export function numbers(text, wide = false) {
  const got = new Set();
  for (const found of written(folded(text).replace(BY_ID, ' '))) {
    const parts = found.match(/\d+/g);
    got.add(parts.join(''));
    if (wide && /^[\d ]+$/.test(found) && parts.every((p) => p.length >= 4)) parts.forEach((p) => got.add(p));
  }
  return new Set([...got].filter((x) => x.length >= 4));
}

// Those written with a + and so with their country code.
export const withCountry = (text) => new Set(written(folded(text)).filter((x) => x[0] === '+').map((x) => x.replace(/\D/g, '')).filter((x) => x.length >= 8));

const byId = (text) => (bare(text).match(BY_ID) ?? []).map((key) => key.slice(2));

// Everybody a text can speak of, whatever it says of them.
export const speaksOf = (text) => new Set([...numbers(text, true), ...byId(text),
  ...(folded(text).match(NUMBER) ?? []).filter(isTwo).flatMap((x) => x.match(/\d{4,}/g) ?? [])]);

// The last signs of everybody whom a line names after this word (keep, back,
// allow); none when the line says anything else.
export const named = (word, line) => new Set(SAYS[word].test(plain(line)) ? [...numbers(line), ...byId(line)] : []);

// --- numbers ---------------------------------------------------------------------

// A Brazilian mobile has two valid spellings, 13 digits as people write it and
// 12, without the ninth digit, as WhatsApp often shows it.
export const accountKey = (digits) => digits.replace(/^(55\d{2})9([6-9]\d{7})$/, '$1$2');
export function spellings(digits) {
  const short = accountKey(digits);
  const mobile = /^(55\d{2})([6-9]\d{7})$/.exec(short);
  return mobile ? [short, `${mobile[1]}9${mobile[2]}`] : [digits];
}

// --- the figures ------------------------------------------------------------------

const N = '(\\d{1,3}(?:[.,]\\d{3})+|\\d{1,7})';
const UP_TO = `(?:(?:${[
  'make it|set it to|change it to|answer|answer only|answer up to|answer at most|send|send only|send at most|only|up to|at most|no more than|not more than',
  'responda|responda ate|atenda|atenda ate|mande|mande ate|envie|envie ate|ate|so|no maximo|nao mais (?:de|que|do que)',
  'responde|responde hasta|atiende|envia|hasta|solo|como maximo|no mas de',
].join('|')}) )?`;
const PER_DAY = '(?:a|per|each|every|por|ao|al|cada) (?:day|dia)';
const LINES = 'lines?|messages?|mensagens|mensagem|linhas?|mensajes?|lineas?';
const ANSWERS = 'answers?|replies|reply|responses?|respostas?|respuestas?';
const SAID = [
  ['lines', new RegExp(`^${UP_TO}${N} (?:${LINES})(?: (?:(?:per|for each|to each|por|para cada) (?:person|pessoa|persona)|each))?$`)],
  ['day', new RegExp(`^${UP_TO}${N} (?:${ANSWERS}) ${PER_DAY}$`)],
  ['day', new RegExp(`^(?:no limit (?:of|on|for)|sem limite (?:de|para)|sin limite (?:de|para)) (?:the |as |las )?(?:${ANSWERS})(?: ${PER_DAY})?$`)],
  ['quiet-days', new RegExp(`^(?:(?:give (?:it |them |chats )?back after|devolva (?:depois de|apos)|devuelve(?:lo|los)? despues de) )?${N} (?:quiet days?|dias? (?:quietos?|parados?|tranquilos?|sem mensage(?:m|ns)|sin mensajes?))$`)],
  ['quiet-days', /^(?:no quiet days|sem dias (?:quietos|parados)|sin dias (?:tranquilos|quietos))$/],
];
// What takes a figure back is read widely, for a figure can cost the business money: a
// number in digits or in words, a limit, a no in whatever form. One word too many here
// makes an owner say it again, no more.
const AGAINST = new RegExp(`\\b(?:\\d|(?:${[
  'two|three|four|five|six|seven|eight|nine|ten|twenty|thirty|forty|fifty|sixty|seventy|eighty|ninety|hundreds?|thousands?',
  'dois|duas|tres|quatro|cinco|seis|sete|oito|nove|dez|vinte|trinta|quarenta|cinquenta|sessenta|setenta|oitenta|noventa|cem|cento|mil|duzent[oa]s|trezent[oa]s|quinhent[oa]s|\\w*cent[oa]s',
  'cuatro|siete|ocho|nueve|diez|veinte|treinta|cuarenta|cincuenta|sesenta|ochenta|cien|ciento|quinient[oa]s|\\w*cient[oa]s',
  'limit(?:s|ed)?|limites?|caps?|max|maximum|maxim[oa]|most|ceiling|teto|tope|less|fewer|lower|reduce|menos|menor|baix[ae]|baj[ae]|reduz\\w*|reduc\\w*|too|enough|demais|demasiad[oa]s?|chega|basta',
  'no|nope|nah|not|nao|never|nunca|jamais|nor|nem|cannot|cant|dont|doesnt|didnt|isnt|wont|shouldnt|wouldnt',
  'wait|stop|cancel\\w*|undo|forget|instead|actually|changed?|mistake|wrong|sorry|leave|keep|back|before|revert',
  'esper[ae]|pare|deix[ae]|mantenha|mantem|manter|volt[ae]|voltar|antes|melhor|desculp[ae]|errado|errei|engan\\w*|mud[ae]|mudei|esquec[ae]|desfa\\w*|anul\\w*',
  'dej[ae]\\w*|manten\\w*|vuelv[ae]|volver|mejor|perdon|equivoqu\\w*|cambi\\w*|olvid\\w*',
].join('|')})\\b)`);
const NO_SIGN = /[\u{1F44E}\u{274C}\u{1F6AB}\u{26D4}\u{1F6D1}\u{1F645}\u{270B}]/u;

// {name, n} when a sentence, as alone gives it, says one figure and nothing
// else; n null for "no limit" and "no quiet days". null for every other one.
export function figureSaid(line) {
  for (const [name, words] of SAID) {
    const said = words.exec(line);
    if (said) return { name, n: said[1] ? Number(said[1].replace(/\D/g, '')) : null };
  }
  return null;
}

// Whether a newer line of the owner's takes their word on that figure back. A line that
// says another figure, or gives somebody back, and nothing else, has no part in it.
export function takesBack(name, text) {
  const said = figureSaid(alone(text));
  if (said) return said.name === name;
  if (['back', 'allow'].some((word) => named(word, sentenceOf(text)).size)) return false;
  return closes(text) || AGAINST.test(plain(text)) || NO_SIGN.test(text);
}

// What takes the yes to the door back, as a whole line or as its beginning. The list is
// short on purpose: a word that is not on it lets the door open, and "close the door"
// shuts it at any time.
const UNSAID = new RegExp(`^(?:${[
  'no|wait|stop|cancel|dont|not yet|not now|hold on|hang on|one moment|later|never ?mind|close it|pause',
  'nao|espera|perai|calma|aguarda|segura|agora nao|ainda nao|depois|desisto|cancela|fecha',
  'un momento|ahora no|todavia no|luego|cierralo|detente|pausa',
].join('|')})\\b`);
export const unsaysYes = (text) => !figureSaid(alone(text)) && (closes(text) || NO_SIGN.test(text)
  || String(text).split('\n').some((line) => UNSAID.test(plain(line).replace(POLITE, ''))));

// The line with which an owner sets a figure.
export function exampleOf(name, n) {
  if (name === 'lines') return `${n} lines`;
  if (name === 'day') return n === null ? 'no limit of answers' : `${n} answers a day`;
  return n === null ? 'no quiet days' : `give back after ${n} quiet days`;
}
