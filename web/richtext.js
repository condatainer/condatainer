/* ── Message text parts ──────────────────────
   splitSpans cuts a message into parts, in order. A part is
   {text, code, block}: plain text has neither flag, an inline chunk has code,
   a block chunk has code and block.
   - A fence is three backticks, text with a character other than white space,
     and three backticks. The text may span lines. A newline right after the
     opening fence and one right before the closing fence are dropped.
   - A span is two backticks around one or more characters, none of them a
     backtick or a line end.
   - Every other backtick stays text. A fence is read before a span. */
function splitSpans(text) {
  const parts = [];
  const re = /```\n?([\s\S]+?)\n?```|`([^`\n]+)`/g;
  let last = 0, m;
  while ((m = re.exec(text)) !== null) {
    const block = m[1] !== undefined;
    const body = block ? m[1] : m[2];
    if (block && body.trim() === '') continue;
    if (m.index > last) parts.push({ text: text.slice(last, m.index), code: false, block: false });
    parts.push({ text: body, code: true, block });
    last = m.index + m[0].length;
  }
  if (last < text.length) parts.push({ text: text.slice(last), code: false, block: false });
  return parts;
}

/* plainText is the message without its backticks and fences. */
function plainText(text) {
  return splitSpans(text).map(p => p.text).join('');
}

if (typeof module !== 'undefined') module.exports = { splitSpans, plainText };
