const test = require('node:test');
const assert = require('node:assert');
const { splitSpans, plainText } = require('../richtext.js');

const t = s => ({ text: s, code: false, block: false });
const c = s => ({ text: s, code: true, block: false });
const b = s => ({ text: s, code: true, block: true });

const cases = {
  'no span':             ['plain text', [t('plain text')]],
  'one span':            ['Password: `k3x9f2ab`', [t('Password: '), c('k3x9f2ab')]],
  'two spans':           ['`a` and `b c`', [c('a'), t(' and '), c('b c')]],
  'span at the end':     ['run `x` now', [t('run '), c('x'), t(' now')]],
  'unpaired backtick':   ['a ` b', [t('a ` b')]],
  'empty pair':          ['a `` b', [t('a `` b')]],
  'span over a line end': ['a `b\nc` d', [t('a `b\nc` d')]],
  'url inside a span':   ['open `https://x.org/a` now', [t('open '), c('https://x.org/a'), t(' now')]],
  'url outside a span':  ['go to https://x.org and use `ABCD-1234`', [t('go to https://x.org and use '), c('ABCD-1234')]],
  'fence with lines':    ['Run:\n```\ncnt run \\\n  -e x.img\n```\ndone', [t('Run:\n'), b('cnt run \\\n  -e x.img'), t('\ndone')]],
  'fence on one line':   ['go ```ls -l``` now', [t('go '), b('ls -l'), t(' now')]],
  'fence with a backtick': ['```echo `date` ok```', [b('echo `date` ok')]],
  'unclosed fence':      ['a ```b c', [t('a ```b c')]],
  'empty fence':         ['a ``` ``` b', [t('a ``` ``` b')]],
  'fence beside a span': ['`a` then ```b c```', [c('a'), t(' then '), b('b c')]],
  'empty text':          ['', []],
};

for (const [name, [input, want]] of Object.entries(cases)) {
  test(name, () => assert.deepStrictEqual(splitSpans(input), want));
}

test('plainText drops backticks and fences', () => {
  assert.strictEqual(plainText('Password: `k3x9f2ab`'), 'Password: k3x9f2ab');
  assert.strictEqual(plainText('Run:\n```\nls \\\n  -l\n```'), 'Run:\nls \\\n  -l');
  assert.strictEqual(plainText('one ` unpaired'), 'one ` unpaired');
});
