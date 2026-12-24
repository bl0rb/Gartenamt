// Führt eine ausgelieferte Seite samt ihren Skripten in node aus: gerade so viel
// Browser, wie die Vorlagen brauchen. Das Markup wird aufgezeichnet - für die
// Prüfung zählt, WAS als HTML in die Seite geht - und zu einem einfachen Baum
// geparst, damit Formularwerte und Selektoren wie im Browser antworten.
//
// Aufruf: node browser.js <basis-url> <pfad>, das Szenario kommt über stdin.
'use strict';
const vm = require('vm');
const fs = require('fs');

const [base, path] = process.argv.slice(2);
const szenario = fs.readFileSync(0, 'utf8');
const result = { html: [], text: [], confirms: [], errors: [], value: null };

class Element {
    constructor(tag, attrs = {}) {
        const klassen = new Set((attrs.class || '').split(/\s+/).filter(Boolean));
        Object.assign(this, {
            tagName: tag, attrs, id: attrs.id || '', name: attrs.name || '', type: attrs.type || '',
            checked: 'checked' in attrs, disabled: 'disabled' in attrs, style: {}, dataset: {}, children: [],
            parent: null, selectedOptions: [], listeners: {}, validity: { badInput: false }, _value: attrs.value,
            classList: {
                add: k => klassen.add(k), remove: k => klassen.delete(k), contains: k => klassen.has(k),
                toggle: (k, an = !klassen.has(k)) => { an ? klassen.add(k) : klassen.delete(k); },
            },
        });
        for (const [k, v] of Object.entries(attrs)) {
            if (k.startsWith('data-')) this.dataset[k.slice(5).replace(/-(\w)/g, (_, c) => c.toUpperCase())] = v;
        }
    }
    // Ein Auswahlfeld ohne gesetzten Wert liefert die markierte, sonst die erste Option.
    get value() {
        if (this._value === undefined && this.tagName === 'select') {
            const optionen = this.querySelectorAll('option');
            const option = optionen.find(o => 'selected' in o.attrs) || optionen[0];
            return option ? option.value : '';
        }
        return this._value ?? '';
    }
    set value(v) { this._value = String(v); }
    set innerHTML(v) { this.children = []; result.html.push({ id: this.id, html: String(v) }); parse(String(v), this); }
    get innerHTML() { return ''; }
    insertAdjacentHTML(_, v) { result.html.push({ id: this.id, html: String(v) }); parse(String(v), this); }
    set textContent(v) { this._text = String(v); if (v) result.text.push(this._text); }
    get textContent() { return this._text || ''; }
    appendChild(c) { c.parent = this; this.children.push(c); return c; }
    append(...c) { c.forEach(e => this.appendChild(e)); }
    replaceChildren(...c) { this.children = []; this.append(...c); }
    addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn); }
    dispatchEvent(e) { (this.listeners[e.type] || []).forEach(fn => fn.call(this, e)); }
    setAttribute() {}
    removeAttribute() {}
    *nachfahren() { for (const c of this.children) { if (c instanceof Element) { yield c; yield* c.nachfahren(); } } }
    querySelectorAll(sel) { return [...this.nachfahren()].filter(e => sel.split(',').some(s => trifft(e, s.trim().split(/\s+/)))); }
    querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
    scrollIntoView() {}
    focus() {}
    reset() {}
    reportValidity() { return true; }
    remove() { if (this.parent) this.parent.children = this.parent.children.filter(c => c !== this); }
}

// Selektoren: Tag, #id, .klasse, [attribut="wert"] (auch ^=), :checked und
// :not([...]), verschachtelt über Leerzeichen.
function trifft(e, teile) {
    if (!trifftTeil(e, teile[teile.length - 1])) return false;
    if (teile.length === 1) return true;
    for (let p = e.parent; p; p = p.parent) if (trifft(p, teile.slice(0, -1))) return true;
    return false;
}
function trifftTeil(e, teil) {
    const nicht = [];
    teil = teil.replace(/:not\(([^)]*)\)/g, (_, s) => { nicht.push(s); return ''; });
    if (nicht.some(s => trifftTeil(e, s))) return false;
    const stuecke = teil.match(/^[a-z]\w*|#[\w-]+|\.[\w-]+|\[[^\]]*\]|:checked/g) || [];
    return stuecke.join('') === teil && stuecke.every(s => {
        if (s === ':checked') return e.checked;
        if (s[0] === '#') return e.id === s.slice(1);
        if (s[0] === '.') return e.classList.contains(s.slice(1));
        if (s[0] !== '[') return e.tagName === s;
        const [, name, op, wert] = /^\[([\w-]+)(?:(\^?=)"?([^"\]]*)"?)?\]$/.exec(s) || [];
        const ist = e.attrs[name];
        return ist !== undefined && (!op || (op === '=' ? ist === wert : ist.startsWith(wert)));
    });
}

const LEER = new Set(['input', 'img', 'br', 'hr', 'meta', 'link', 'source', 'col']);
const klartext = s => s.replace(/&#(\d+);/g, (_, n) => String.fromCodePoint(n))
    .replace(/&lt;/g, '<').replace(/&gt;/g, '>').replace(/&quot;/g, '"').replace(/&amp;/g, '&');
function parse(html, wurzel) {
    let offenes = wurzel;
    const teile = html.replace(/<!--[\s\S]*?-->/g, '').matchAll(/<(\/?)([a-zA-Z]\w*)((?:"[^"]*"|'[^']*'|[^>"'])*)>|([^<]+)/g);
    for (const [, ende, name, rest, text] of teile) {
        if (text !== undefined) {
            if (offenes.tagName === 'textarea') offenes._value = klartext(text);
            continue;
        }
        const tag = name.toLowerCase();
        if (ende) {
            let e = offenes;
            while (e !== wurzel && e.tagName !== tag) e = e.parent;
            if (e !== wurzel) offenes = e.parent;
            continue;
        }
        const attrs = {};
        for (const [, k, wert] of rest.matchAll(/([\w-]+)(?:="([^"]*)")?/g)) attrs[k] = klartext(wert ?? '');
        const e = offenes.appendChild(new Element(tag, attrs));
        if (!LEER.has(tag)) offenes = e;
    }
}

// Offene Anfragen mitzählen, um das Ende aller Folgeaktionen zu erkennen.
let offen = 0;
function zaehlendesFetch(url, options) {
    offen++;
    return fetch(new URL(url, base), options).then(async r => {
        const body = await r.arrayBuffer();
        return new Response(body, { status: r.status, headers: r.headers });
    }).finally(() => { offen--; });
}
async function ruhe() {
    for (let still = 0; still < 3;) {
        await new Promise(r => setTimeout(r, 5));
        still = offen === 0 ? still + 1 : 0;
    }
}

process.on('unhandledRejection', e => result.errors.push(String(e)));

(async () => {
    const page = await (await fetch(new URL(path, base))).text();

    const document = new Element('#document');
    parse(page.replace(/<script\b[\s\S]*?<\/script>/g, ''), document);
    Object.assign(document, {
        body: new Element('body'),
        createElement: tag => new Element(tag),
        getElementById: id => [...document.nachfahren()].find(e => e.id === id) || null,
        getElementsByClassName: () => [],
    });
    const window = Object.assign(new Element('window'), { location: new URL(path, base) });
    const ctx = vm.createContext({
        document, window, console, URL, URLSearchParams,
        fetch: zaehlendesFetch,
        setTimeout: () => 0,
        alert: m => result.text.push(String(m)),
        confirm: m => { result.confirms.push(m); return true; },
        Event: class { constructor(type) { this.type = type; } },
    });

    // Skripte in Dokumentreihenfolge; Fremdbibliotheken bleiben draußen.
    for (const [, attrs, inline] of page.matchAll(/<script\b([^>]*)>([\s\S]*?)<\/script>/g)) {
        const src = /src="([^"]+)"/.exec(attrs);
        if (src && src[1].includes('/vendor/')) continue;
        vm.runInContext(src ? await (await fetch(new URL(src[1], base))).text() : inline, ctx);
    }
    document.dispatchEvent({ type: 'DOMContentLoaded' });
    window.dispatchEvent({ type: 'load' });
    await ruhe();

    // Ab hier zählt nur noch, was das Szenario auslöst.
    result.html = []; result.text = []; result.confirms = []; result.errors = [];
    result.value = await vm.runInContext(`(async () => { ${szenario} })()`, ctx) ?? null;
    await ruhe();
    console.log(JSON.stringify(result));
    process.exit(0);
})().catch(e => { console.error(e); process.exit(1); });
