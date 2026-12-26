// Finds math that was typed without LaTeX delimiters, such as "n^5 - n",
// "2√(ab)" or a bare \frac{a}{b}, so the page can typeset it. Every symbol
// is kept and nothing is reordered. Text is only taken for math if it parses
// as an expression and has a clear sign of one: a power, an index, a root, a
// relation or a LaTeX command. The rest stays as typed.
"use strict";

const MathText = (() => {
  const FUNCS = "sin|cos|tan|cot|sec|csc|arcsin|arccos|arctan|sinh|cosh|tanh|log|ln|exp|gcd|lcm|max|min|det|deg|dim|ker";
  const TEX_FUNCS = new Set(["lcm"]); // not commands of KaTeX
  const GREEK = { α: "\\alpha", β: "\\beta", γ: "\\gamma", δ: "\\delta", ε: "\\varepsilon", θ: "\\theta", λ: "\\lambda", μ: "\\mu", π: "\\pi", σ: "\\sigma", φ: "\\varphi", ω: "\\omega" };
  const SUP = "⁰¹²³⁴⁵⁶⁷⁸⁹", SUB = "₀₁₂₃₄₅₆₇₈₉";
  const RELS = { "≤": "\\le ", "≥": "\\ge ", "≠": "\\ne ", "≡": "\\equiv ", "∣": "\\mid ", "∤": "\\nmid ", "∈": "\\in ", "<=": "\\le ", ">=": "\\ge ", "!=": "\\ne ", "=": "=", "<": "<", ">": ">" };
  const OPS = { "+": "+", "-": "-", "−": "-", "*": "\\cdot ", "·": "\\cdot ", "×": "\\times ", "/": "/", "%": "\\mathbin{\\%}", "±": "\\pm " };
  const TEX_RELS = /^\\(leq?|geq?|neq?|equiv|n?mid|in|notin|sim|approx|subseteq|subset|to|iff|implies|parallel|perp)(?![a-zA-Z])/;
  const TEX_OPS = /^\\(cdot|times|div|pm|mp|cup|cap|circ|bmod|setminus|cdots|ldots|dots)(?![a-zA-Z])/;

  // parse reads the longest expression of s at i; null if there is none.
  // Returns { end, tex, strong }.
  function parse(s, i) {
    let pos = i, strong = false, depth = 0;
    const rest = () => s.slice(pos);
    const take = (re) => { const m = re.exec(rest()); if (m) pos += m[0].length; return m; };

    function group() { // {...} of LaTeX, copied
      let d = 0;
      for (let j = pos; j < s.length; j++) {
        if (s[j] === "\\") { j++; continue; }
        if (s[j] === "\n" || s[j] === "$") return null;
        if (s[j] === "{") d++;
        else if (s[j] === "}" && --d === 0) { const g = s.slice(pos, j + 1); pos = j + 1; return g; }
      }
      return null;
    }

    function parens(commas) {
      if (depth > 3) return null; // each level may be tried twice
      const at = pos;
      pos++; depth++;
      let out = "(";
      for (;;) {
        take(/^ */);
        const e = expr();
        if (e == null) { pos = at; depth--; return null; }
        out += e;
        take(/^ */);
        if (s[pos] === ")") { pos++; depth--; return out + ")"; }
        if (!commas || s[pos] !== ",") { pos = at; depth--; return null; }
        pos++; out += ", ";
      }
    }

    function base() {
      let m;
      if (s[pos] === "(") return parens(false);
      if (s[pos] === "√") {
        const at = pos;
        pos++;
        const paren = s[pos] === "(", a = base();
        if (a == null) { pos = at; return null; }
        strong = true;
        return `\\sqrt{${paren ? a.slice(1, -1) : a}}`;
      }
      if (s[pos] === "\\") {
        if (TEX_RELS.test(rest()) || TEX_OPS.test(rest())) return null;
        m = take(/^\\[a-zA-Z]+/);
        if (!m || /^\\(begin|end|item|section|text[a-z]+|label|ref|left|right)$/.test(m[0])) { if (m) pos -= m[0].length; return null; }
        let out = m[0];
        const opt = take(/^\[[^\]\n]*\]/);
        if (opt) out += opt[0];
        while (s[pos] === "{") { const g = group(); if (g == null) return null; out += g; }
        strong = true;
        return out + " ";
      }
      if ((m = take(/^\d+(?:\.\d+)?/))) return m[0];
      if ((m = take(new RegExp(`^(?:${FUNCS})(?![a-zA-Z])`)))) {
        const f = TEX_FUNCS.has(m[0]) ? `\\operatorname{${m[0]}}` : `\\${m[0]} `;
        if (s[pos] === "(") { const a = parens(true); return a == null ? null : f + a; }
        const p = scripts(), save = pos;
        take(/^ /);
        const a = base();
        if (a == null) { pos = save; return null; } // "max" and "log" are also words
        return f + p + a;
      }
      if ((m = take(/^[αβγδεθλμπσφω]/))) return GREEK[m[0]] + " ";
      // one letter, or a product of letters such as xy
      if ((m = take(/^(?:[a-d]{2,3}|[k-n]{2}|[pq]{2}|[x-z]{2,3}|[a-zA-Z])(?![a-zA-Z'’])/))) {
        if (/^[a-zA-Z]$/.test(m[0]) && s[pos] === "(") { const save = pos, a = parens(true); if (a != null) return m[0] + a; pos = save; }
        return m[0];
      }
      return null;
    }

    function script() { // what follows ^ or _
      if (s[pos] === "{") return group();
      const neg = take(/^[-−]/);
      if (s[pos] === "(") { const a = parens(false); return a == null ? null : `{${neg ? "-" : ""}${a}}`; }
      const m = take(/^(?:\d+|[a-zA-Z](?![a-zA-Z]))/);
      return m ? `{${neg ? "-" : ""}${m[0]}}` : null;
    }

    function scripts() {
      let out = "";
      for (;;) {
        const save = pos;
        let m = take(/^[⁰¹²³⁴⁵⁶⁷⁸⁹]+/);
        if (m) { out += `^{${[...m[0]].map((c) => SUP.indexOf(c)).join("")}}`; strong = true; continue; }
        m = take(/^[₀₁₂₃₄₅₆₇₈₉]+/);
        if (m) { out += `_{${[...m[0]].map((c) => SUB.indexOf(c)).join("")}}`; strong = true; continue; }
        m = take(/^ ?\^ ?/) || take(/^_/);
        if (!m) { if (s[pos] === "!" && s[pos + 1] !== "=") { pos++; out += "!"; continue; } return out; }
        const e = script();
        if (e == null) { pos = save; return out; }
        strong = true;
        out += m[0].trim() + e;
      }
    }

    function term() { // factors written side by side: 2n, 2(k+1), 3x^2y
      const b = base();
      if (b == null) return null;
      let out = b + scripts();
      for (;;) {
        if (/[\d]/.test(s[pos] || "") || !/[a-zA-Z(√\\αβγδεθλμπσφω]/.test(s[pos] || "")) return out;
        const save = pos, was = strong, f = base();
        if (f == null) { pos = save; strong = was; return out; }
        out += f + scripts();
      }
    }

    function expr() {
      const sign = take(/^[-−+](?=[^\s])/);
      let out = term();
      if (out == null) return null;
      if (sign) out = (sign[0] === "+" ? "+" : "-") + out;
      for (;;) {
        const save = pos, was = strong;
        const gap = take(/^ */)[0];
        let op = null, m;
        if ((m = take(/^(?:<=|>=|!=|[=<>≤≥≠≡∣∤∈])/))) {
          // "=" and "<" without spaces may be code, a link or a tag
          if (gap || /[≤≥≠≡∣∤∈]/.test(m[0]) || strong) { op = RELS[m[0]]; strong = true; }
        } else if ((m = take(TEX_RELS)) || (m = take(TEX_OPS))) { op = m[0] + " "; strong = true; }
        else if ((m = take(/^[-−+*·×/%±]/))) {
          // "x -y" and "a- b" are more likely prose than a difference
          const spaced = s[pos] === " ";
          if (m[0] === "*" && s[pos] === "*") op = null;
          else if (!!gap === spaced) op = OPS[m[0]];
        }
        if (op != null) {
          take(/^ */);
          const neg = take(/^[-−](?=[^\s])/), t = term();
          if (t != null) { out += op + (neg ? "-" : "") + t; continue; }
        }
        pos = save; strong = was;
        return out;
      }
    }

    const tex = expr();
    return tex == null ? null : { end: pos, tex, strong };
  }

  // replace calls put(tex, source) for each piece of math in plain text s
  // and puts what it returns in its place.
  function replace(s, put) {
    let out = "", i = 0;
    while (i < s.length) {
      const before = s[i - 1] || " ";
      if (/[\s([{,;:*"“'—–]/.test(before) && /[-−(√\\\da-zA-Zαβγδεθλμπσφω]/.test(s[i])) {
        const link = /^(?:https?:\/\/|www\.)\S+/.exec(s.slice(i));
        if (link) { out += link[0]; i += link[0].length; continue; }
        const m = parse(s, i), next = m && (s[m.end] || " ");
        if (m && m.strong && /[\s.,;:!?)\]}*"”'’—–|]/.test(next)) {
          out += put(m.tex.trim(), s.slice(i, m.end));
          i = m.end;
          continue;
        }
      }
      out += s[i++];
    }
    return out;
  }

  return { replace };
})();
if (typeof module !== "undefined") module.exports = MathText;
