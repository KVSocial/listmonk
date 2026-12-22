// Finds the spam phrases that the server counted (internal/antipromo/score.go)
// in an editor's document, to highlight them. Text is split into words the same
// way as there.

// Tags that can sit inside a phrase. Any other tag ends the line.
const INLINE = new Set(['A', 'ABBR', 'B', 'BDI', 'BDO', 'BIG', 'CITE', 'CODE', 'DEL', 'DFN', 'EM', 'FONT', 'I', 'INS',
  'KBD', 'MARK', 'Q', 'S', 'SAMP', 'SMALL', 'SPAN', 'STRIKE', 'STRONG', 'SUB', 'SUP', 'TT', 'U', 'VAR', 'WBR']);
const HIDDEN = new Set(['STYLE', 'SCRIPT', 'HEAD', 'TITLE', 'TEMPLATE', 'NOSCRIPT']);

// Web addresses, with or without https://, and email addresses.
const ADDRESS = /\b(?:(?:https?:\/\/|www\.|(?:[a-z0-9-]+\.)+[a-z]{2,}\/)[^\s\p{Z}<>"']*|[\w.+-]+@[\w-]+(?:\.[\w-]+)+)/giu;

// Takes the place of the parts that are left out. A phrase can't run across it.
const GAP = '\ufffc';
// Preserve editor offsets without inserting spaces that would split a URL.
const blank = (s) => GAP.repeat(s.length);

// Splits a line into words with their start and end positions. An empty word
// marks a gap.
export function splitWords(line) {
  // Template expressions and addresses aren't counted.
  const text = line.replace(/\{\{[\s\S]*?\}\}/g, blank).replace(ADDRESS, blank);
  const out = [];
  let chars = [];

  const flush = () => {
    while (chars.length && '-\''.includes(chars[0].c)) chars.shift();
    while (chars.length && '-\''.includes(chars[chars.length - 1].c)) chars.pop();
    if (chars.length) {
      out.push({ word: chars.map((c) => c.c).join(''), start: chars[0].at, end: chars[chars.length - 1].end });
    }
    chars = [];
  };

  let at = 0;
  Array.from(text).forEach((ch) => {
    const end = at + ch.length;
    const c = ch.toLowerCase().normalize('NFD').replace(/\p{Mn}/gu, '').replace(/[‘’]/g, '\'');
    const inNumber = /[.,]/.test(ch) && /\p{Nd}/u.test(text[at - 1] || '') && /\p{Nd}/u.test(text[end] || '');

    if (/^[\p{L}\p{Nd}%#$€£\-']+$/u.test(c) || inNumber) {
      chars.push({ c, at, end });
    } else if (c !== '' && !/[\u200b-\u200d\u00ad\ufeff]/.test(c)) {
      flush();
      if (c === GAP && text[at - 1] !== GAP) out.push({ word: '', start: at, end });
    }
    at = end;
  });
  flush();

  return out;
}

// Returns the [start, end] positions of the phrases in a line. Where phrases
// overlap, the one with the most words wins, and then the first.
export function findPhrases(line, phrases) {
  const words = splitWords(line);
  const used = new Array(words.length).fill(false);
  const hits = [];
  const out = [];

  phrases.map((p) => p.split(' ')).forEach((p) => {
    for (let i = 0; i + p.length <= words.length; i += 1) {
      if (p.every((w, n) => words[i + n].word === w)) {
        hits.push({ at: i, end: i + p.length });
      }
    }
  });

  hits.sort((a, b) => (b.end - b.at) - (a.end - a.at) || a.at - b.at).forEach(({ at, end }) => {
    if (!used.slice(at, end).includes(true)) {
      used.fill(true, at, end);
      out.push([words[at].start, words[end - 1].end]);
    }
  });

  return out;
}

// Returns the DOM ranges of the phrases under root.
export function findRanges(root, phrases) {
  const lines = [[]];
  const walk = (node) => {
    if (node.nodeType === Node.TEXT_NODE) {
      lines[lines.length - 1].push(node);
    } else if (node.nodeType === Node.ELEMENT_NODE && !HIDDEN.has(node.nodeName)) {
      const isBlock = !INLINE.has(node.nodeName);
      if (isBlock) lines.push([]);
      node.childNodes.forEach(walk);
      if (isBlock) lines.push([]);
    }
  };
  walk(root);

  const out = [];
  lines.filter((nodes) => nodes.length > 0).forEach((nodes) => {
    // Finds the text node, and the position in it, of a character in the line.
    const locate = (pos) => {
      let rest = pos;
      const node = nodes.find((n) => {
        if (rest < n.data.length) return true;
        rest -= n.data.length;
        return false;
      });
      return [node, rest];
    };

    findPhrases(nodes.map((n) => n.data).join(''), phrases).forEach(([start, end]) => {
      const range = root.ownerDocument.createRange();
      const [last, offset] = locate(end - 1);
      range.setStart(...locate(start));
      range.setEnd(last, offset + 1);
      out.push(range);
    });
  });

  return out;
}
