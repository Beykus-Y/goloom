import createDOMPurify from 'dompurify';
import MarkdownIt from 'markdown-it';
import hljs from 'highlight.js/lib/core';
import javascript from 'highlight.js/lib/languages/javascript';
import typescript from 'highlight.js/lib/languages/typescript';
import python from 'highlight.js/lib/languages/python';
import go from 'highlight.js/lib/languages/go';
import bash from 'highlight.js/lib/languages/bash';
import json from 'highlight.js/lib/languages/json';
import sql from 'highlight.js/lib/languages/sql';
import xml from 'highlight.js/lib/languages/xml';
import katex from 'katex';

for (const [name, grammar] of Object.entries({javascript, typescript, python, go, bash, json, sql, xml})) {
  hljs.registerLanguage(name, grammar);
}

export function markdownRenderer(windowObject) {
  const purify = createDOMPurify(windowObject);
  const md = new MarkdownIt({
    html: false, linkify: false, breaks: false,
    highlight(code, language) {
      return language && hljs.getLanguage(language)
        ? hljs.highlight(code, {language, ignoreIllegals:true}).value
        : '';
    },
  });
  md.validateLink = href => {
    try {
      const target = new URL(href);
      return target.protocol === 'https:' && !target.username && !target.password;
    } catch { return false; }
  };
  md.renderer.rules.image = (tokens, index) => md.utils.escapeHtml(tokens[index].content);
  md.renderer.rules.link_open = (tokens, index, options, env, self) => {
    tokens[index].attrSet('target', '_blank');
    tokens[index].attrSet('rel', 'noopener noreferrer');
    tokens[index].attrSet('referrerpolicy', 'no-referrer');
    return self.renderToken(tokens, index, options);
  };

  function renderMath(source, displayMode) {
    return katex.renderToString(source, {
      trust:false, strict:'error', throwOnError:false, displayMode, maxExpand:100, maxSize:12,
    });
  }
  md.inline.ruler.before('escape', 'math_inline', (state, silent) => {
    const start = state.pos;
    const opening = state.src.startsWith('\\(', start) ? '\\(' : state.src[start] === '$' && state.src[start + 1] !== '$' ? '$' : '';
    if (!opening) return false;
    const closing = opening === '$' ? '$' : '\\)';
    const from = start + opening.length;
    if (!state.src[from] || /\s/.test(state.src[from])) return false;
    let end = from;
    while (end < state.posMax && state.src[end] !== '\n') {
      if (state.src.startsWith(closing, end) && state.src[end - 1] !== '\\') break;
      end++;
    }
    if (end === from || end - from > 4096 || end >= state.posMax || !state.src.startsWith(closing, end)
      || /\s/.test(state.src[end - 1]) || (opening === '$' && /[\d$]/.test(state.src[end + 1] ?? ''))) return false;
    if (!silent) state.push('math_inline', '', 0).content = state.src.slice(from, end);
    state.pos = end + closing.length;
    return true;
  });
  md.block.ruler.before('fence', 'math_block', (state, startLine, endLine, silent) => {
    const first = state.getLines(startLine, startLine + 1, state.blkIndent, false).trim();
    const open = first.startsWith('$$') ? '$$' : first.startsWith('\\[') ? '\\[' : '';
    if (!open || state.sCount[startLine] - state.blkIndent >= 4) return false;
    const close = open === '$$' ? '$$' : '\\]';
    let line = startLine;
    let value = first.slice(open.length);
    while (!value.trimEnd().endsWith(close)) {
      if (++line >= endLine || value.length > 4096) return false;
      value += '\n' + state.getLines(line, line + 1, state.blkIndent, false);
    }
    if (value.length > 4096) return false;
    if (silent) return true;
    const token = state.push('math_block', '', 0);
    token.block = true;
    token.map = [startLine, line + 1];
    token.content = value.trimEnd().slice(0, -close.length);
    state.line = line + 1;
    return true;
  });
  md.renderer.rules.math_inline = (tokens, index) => renderMath(tokens[index].content, false);
  md.renderer.rules.math_block = (tokens, index) => renderMath(tokens[index].content, true);

  purify.addHook('afterSanitizeAttributes', node => {
    if (node.tagName === 'A') {
      const href = node.getAttribute('href');
      if (!href || !md.validateLink(href)) node.removeAttribute('href');
      node.setAttribute('target', '_blank');
      node.setAttribute('rel', 'noopener noreferrer');
      node.setAttribute('referrerpolicy', 'no-referrer');
    }
  });
  return value => purify.sanitize(md.render(String(value ?? '')), {
    USE_PROFILES:{html:true, mathMl:true, svg:true},
    FORBID_TAGS:['img','iframe','video','audio','object','form','style','input','button','picture','source','foreignObject','image','use'],
    FORBID_ATTR:['src','srcset','background','action','formaction','xlink:href','ping'],
    ALLOW_DATA_ATTR:false,
  });
}
