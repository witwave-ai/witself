const shortEscapes = {
  a: '\x07', b: '\b', f: '\f', n: '\n', r: '\r', t: '\t', v: '\v', '"': '"', '\\': '\\',
};

function decodeGoString(text) {
  // Hex and octal escapes specify bytes. Adjacent byte escapes can encode a
  // single UTF-8 character, while Unicode escapes specify code points directly.
  const escapes = /(?:\\(?:x[\da-fA-F]{2}|[0-7]{3}))+|\\(?:u[\da-fA-F]{4}|U[\da-fA-F]{8}|.)/gu;
  return text.replace(escapes, escape => {
    const kind = escape[1];
    if (kind === 'u' || kind === 'U') return String.fromCodePoint(Number.parseInt(escape.slice(2), 16));
    if (Object.hasOwn(shortEscapes, kind)) return shortEscapes[kind];
    const bytes = escape.slice(1).split('\\').map(byte =>
      byte.startsWith('x') ? Number.parseInt(byte.slice(1), 16) : Number.parseInt(byte, 8));
    return Buffer.from(bytes).toString('utf8');
  });
}

function newlines(text) {
  return text.split('\n').length - 1;
}

function* goStrings(source) {
  // Recognize comments and runes as whole lexemes so quotes inside them are
  // ignored. The starting delimiter distinguishes the two string forms.
  const lexemes = /\/\/[^\n]*|\/\*[\s\S]*?(?:\*\/|$)|"(?:\\[^\n]|[^"\\\n])*"|'(?:\\[^\n]|[^'\\\n])*'|`[^`]*`/gu;
  let end = 0;
  let line = 1;
  for (const match of source.matchAll(lexemes)) {
    const [lexeme] = match;
    line += newlines(source.slice(end, match.index));
    const raw = lexeme[0] === '`';
    if (raw || lexeme[0] === '"') {
      const body = lexeme.slice(1, -1);
      yield {text: raw ? body : decodeGoString(body), raw, line};
    }
    end = match.index + lexeme.length;
    line += newlines(lexeme);
  }
}

export function findGoDocReferences(source, documents) {
  const matchers = documents.map(path => {
    const escapedPath = path.replace(/[.*+?^${}()|[\]\\]/gu, '\\$&');
    // A relative prefix such as ../../ still names the document.
    return [path, new RegExp(String.raw`(?<![\p{L}\p{Nd}_.\-/])(?:\.{1,2}/)*${escapedPath}(?![\p{L}\p{Nd}_-]|\.[\p{L}\p{Nd}])`, 'gu')];
  });
  const references = [];
  for (const {text, raw, line} of goStrings(source)) {
    const normalized = text.replaceAll('\\', '/');
    for (const [path, matcher] of matchers) {
      for (const match of normalized.matchAll(matcher)) {
        references.push({path, line: line + (raw ? newlines(text.slice(0, match.index)) : 0)});
      }
    }
  }
  return references;
}
