import fs from 'node:fs';
import path from 'node:path';
import { parseArgs } from 'node:util';
import { cityRoot, doctorRows, request } from './service.mjs';
import { check, present, Refusal } from './state.mjs';

const [kind, verb, ...args] = process.argv.slice(2);
const { GC_CITY_NAME: city, GC_CITY_PATH: base, GC_API_BASE_URL: api } = process.env;
const root = () => cityRoot(api, city) + '/svc/imessage';
const flags = {
  'reply-current': 'to key body-file word-ref',
  publish: 'chat key body-file word-ref', upload: 'chat key file type word-ref',
  read: 'chat', list: '', open: 'chat word-ref ask-first', close: 'chat',
  status: '', resolve: 'key outcome', proof: 'key chat word-ref',
};
async function execute() {
  if (kind === 'doctor') {
    if (!base || !fs.existsSync(path.join(base, '.gc', 'imessage', 'pin.json'))) {
      console.log('Refused. Private pin required.');
      return 2;
    }
    if (process.platform !== 'darwin') {
      console.log('Red. This service requires a Mac.');
      return 2;
    }
    const rows = await doctorRows(base);
    const color = rows[verb];
    check(['green', 'yellow', 'red'].includes(color), 'row');
    const cause = { account: rows.accountCause, store: rows.storeCause }[verb];
    if (['messages-closed', 'scripting-permission', 'program-missing', 'program-changed',
      'program-unpinned'].includes(cause)) console.log(verb, color, cause);
    else console.log(verb, color);
    return { green: 0, yellow: 1, red: 2 }[color];
  }
  const keys = flags[verb].split(' ').filter(Boolean);
  const options = Object.fromEntries(keys.map(k => [k, { type: k === 'ask-first' ? 'boolean' : 'string' }]));
  const { values: v, tokens } = parseArgs({ args, options, tokens: true });
  check(new Set(tokens.map(t => t.name)).size === tokens.length, 'duplicate');
  for (const k of keys) {
    if ((k === 'word-ref' && verb !== 'open') || k === 'ask-first' || (k === 'chat' && verb === 'proof')) continue;
    check(present(v[k]), 'argument');
  }
  const data = { chat: v.chat, key: v.key, word: v['word-ref'], to: v.to,
    askFirst: v['ask-first'], outcome: v.outcome };
  if (v['body-file']) data.text = fs.readFileSync(v['body-file'], 'utf8');
  if (v.file) data.file = { data: fs.readFileSync(v.file).toString('base64'), type: v.type };
  const result = await request(root() + '/commands/' + verb, data);
  console.log(JSON.stringify(result));
  return ['failed', 'unsure'].includes(result.state) ? 1 : 0;
}
execute().then(code => { process.exitCode = code; }).catch(e => {
  console.log('Refused.', e instanceof Refusal ? e.message
    : 'Check arguments, status, permission and the approval reference. Preserve the original key.');
  process.exitCode = 2;
});
