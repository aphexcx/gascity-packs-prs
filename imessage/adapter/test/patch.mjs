import fs from 'node:fs';

// The lines that the patch adds to one file of imsg.
const patch = fs.readFileSync(new URL('../../imsg/line.patch', import.meta.url), 'utf8');
export function added(file) {
  const part = patch.split(/^diff --git /m).find(x => x.startsWith('a/' + file + ' '));
  return part.slice(part.indexOf('\n@@')).split('\n').filter(l => l.startsWith('+'))
    .map(l => l.slice(1)).join('\n');
}

// A Swift string literal of the patch, with its interpolated names filled in.
const swift = added('Sources/IMsgCore/StoreFloor.swift');
const literal = (start, end) => swift.split(start)[1].split(end)[0];
export function floorViews({ row, chat, date, refused }) {
  const names = { row, chat, date, passed: refused.join(','),
    above: literal('let above = "', '"\n'), joins: literal('let joins = "', '"\n') };
  let sql = literal('try db.execute(\n      """\n', '\n      """');
  while (sql.includes('\\(')) sql = sql.replace(/\\\((\w+)\)/g, (_, name) => {
    if (!(name in names)) throw new Error('unknown name in the patch: ' + name);
    return names[name];
  });
  return sql;
}

export const automation = added('Sources/IMsgCore/LineSender.swift')
  .split('static let script = #"""\n')[1].split('\n    """#')[0].replace(/^ {4}/gm, '');
