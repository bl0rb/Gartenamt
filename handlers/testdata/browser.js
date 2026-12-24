// Führt eine ausgelieferte Seite samt ihren Skripten in node aus: gerade so viel
// Browser, wie die Vorlagen brauchen. Das Markup wird nicht geparst, sondern
// aufgezeichnet - für die Prüfung zählt, WAS als HTML in die Seite geht.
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
        Object.assign(this, {
            tagName: tag, id: attrs.id || '', name: attrs.name || '', value: attrs.value || '',
            checked: 'checked' in attrs, disabled: false, style: {}, dataset: {}, children: [],
            selectedOptions: [], listeners: {},
            classList: { add() {}, remove() {}, toggle() {}, contains() { return false; } },
        });
    }
    set innerHTML(v) { this.children = []; result.html.push({ id: this.id, html: String(v) }); }
    get innerHTML() { return ''; }
    insertAdjacentHTML(_, v) { result.html.push({ id: this.id, html: String(v) }); }
    set textContent(v) { this._text = String(v); if (v) result.text.push(this._text); }
    get textContent() { return this._text || ''; }
    appendChild(c) { this.children.push(c); return c; }
    append(...c) { this.children.push(...c); }
    replaceChildren(...c) { this.children = c; }
    addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn); }
    dispatchEvent(e) { (this.listeners[e.type] || []).forEach(fn => fn.call(this, e)); }
    setAttribute() {}
    removeAttribute() {}
    querySelector() { return null; }
    querySelectorAll() { return []; }
    scrollIntoView() {}
    focus() {}
    reset() {}
    reportValidity() { return true; }
    remove() {}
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

    const elements = [];
    for (const [, tag, rest] of page.replace(/<script\b[\s\S]*?<\/script>/g, '').matchAll(/<([a-z]\w*)\b([^>]*)>/g)) {
        const attrs = {};
        for (const [, name, value] of rest.matchAll(/([\w-]+)(?:="([^"]*)")?/g)) attrs[name] = value ?? '';
        elements.push(new Element(tag, attrs));
    }

    const document = new Element('#document');
    Object.assign(document, {
        body: new Element('body'),
        createElement: tag => new Element(tag),
        getElementById: id => elements.find(e => e.id === id) || null,
        getElementsByClassName: () => [],
        querySelector: sel => elements.find(e => e.tagName === sel) || null,
    });
    const window = new Element('window');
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
