// nina-visitor-card: nina-visitor-form (beta), the visitor form at reception (nina-narratives s-9e82adeb, design v2). The office's Google Doc
// template, its {{placeholders}} as fields (typed here, or what the visitor told Nina), the document shown filled in,
// a pen to sign with, then Sign and Done; Next visitor clears it all. The signed PDF goes to the office's Drive
// through the plugin's module (gmod/visitor.go); nothing of a visitor is kept on the tablet. It extends her card
// frame (window.Nina) and calls its module through her panel (plugin_call to /ui/visitor…).
await customElements.whenDefined("nina-whatsapp-card"); // nina-cards.js loaded: window.Nina is there
const { Base, api, stream } = window.Nina;
const PLUGIN = "google-services";
const call = (path, body) => api("/api/do", { action: "plugin_call", arg: JSON.stringify({ plugin: PLUGIN, path, body: body || {} }) });
const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]);
const label = (n) => n.replace(/_/g, " ").replace(/^./, (c) => c.toUpperCase());
const pad = (n) => String(n).padStart(2, "0");
const DONE_CLEAR = 2 * 60 * 1000, IDLE_CLEAR = 10 * 60 * 1000;
const W = 600, H = 200; // the drawing sent: a fixed size whatever the screen (a PNG of a few KB)

class NinaVisitorCard extends Base {
  get css() {
    return `
      .fields { display: grid; grid-template-columns: max-content 1fr; gap: 6px 10px; align-items: center; margin: 6px 0; }
      .fields input { font-size: 1.1em; padding: 6px 8px; }
      iframe { width: 100%; height: 38vh; border: 0; border-radius: 8px; background: #fff; }
      .padbox { position: relative; margin: 8px 0; }
      canvas { width: 100%; aspect-ratio: 3 / 1; background: #fff; border-radius: 8px; touch-action: none; display: block; }
      .padbox .hint { position: absolute; left: 12px; bottom: 8px; color: #888; pointer-events: none; }
      .actions { display: flex; gap: 10px; justify-content: flex-end; }
      .actions button { font-size: 1.1em; padding: 8px 18px; }
      .done { text-align: center; padding: 30px 0; font-size: 1.3em; } .done[hidden], .form[hidden] { display: none; }
      .msg { min-height: 1.2em; } .err { color: #f0a08a; } .why { opacity: .7; font-size: .85em; }`;
  }
  setConfig(c) {
    this.c = c || {};
    if (this.root) return;
    const el = this.frame(null, 0, "mdi:draw-pen", "Visitor form (beta)", "please read it, fill it in and sign it");
    el.innerHTML = `
      <div class="form">
        <div class="fields"></div>
        <iframe sandbox="" title="the document"></iframe>
        <div class="padbox"><canvas width="${W}" height="${H}"></canvas><div class="hint">sign here</div></div>
        <div class="actions"><button class="ghost clear">Clear</button><button class="sign" disabled>Sign</button></div>
        <div class="msg"></div>
      </div>
      <div class="done" hidden><div>Thank you. You can ask Nina for the way now.</div><p><button class="next">Next visitor</button></p></div>`;
    const q = (x) => this.root.querySelector(x);
    this.pad(q("canvas"));
    q(".clear").addEventListener("click", () => { this.wipe(); this.touched(); });
    q(".sign").addEventListener("click", () => this.sign());
    q(".next").addEventListener("click", () => this.next());
  }
  getCardSize() { return 8; }
  connectedCallback() {
    if (this.listening) return;
    this.listening = true;
    stream().addEventListener("ev", (m) => {
      const e = JSON.parse(m.data);
      if (e.ev === "plugin" && e.plugin === PLUGIN && e.event === "visitor_form") this.load(); // Nina brought it up
    });
    this.load();
  }
  // its fields and the template, from the module; what the visitor told Nina filled in, what was typed kept
  async load() {
    const r = await call("/ui/visitor").catch((e) => ({ error: String(e) }));
    const q = (x) => this.root.querySelector(x);
    if (r.error) { this.fail(r.error); q(".sign").disabled = true; return; }
    this.html = r.html || "";
    const box = q(".fields"), typed = this.values();
    box.replaceChildren();
    for (const f of r.fields || []) {
      const l = document.createElement("label"), i = document.createElement("input");
      l.textContent = label(f.name); i.name = f.name; i.maxLength = 200; i.autocomplete = "off";
      i.value = typed[f.name] || f.value || "";
      i.addEventListener("input", () => { this.show(); this.touched(); });
      box.append(l, i);
    }
    this.say("");
    this.show();
  }
  values() {
    const v = {};
    for (const i of this.root.querySelectorAll(".fields input")) v[i.name] = i.value.trim();
    return v;
  }
  // the document as it will be signed (the drawing's place marked), in a frame with no scripts
  show() {
    const v = this.values(), now = new Date();
    const date = `${now.getFullYear()}-${pad(now.getMonth() + 1)}-${pad(now.getDate())}`, time = `${pad(now.getHours())}:${pad(now.getMinutes())}`;
    const doc = this.html.replace(/\{\{([^{}]*)\}\}/g, (_, raw) => {
      const n = raw.trim().toLowerCase().replace(/ /g, "_");
      const role = ["date", "time", "signature"].find((r) => n === r || n.endsWith("_" + r)); // gmod role(): {{visit_date}} too
      if (role === "date") return date;
      if (role === "time") return time;
      if (role === "signature") return "<i>(your signature)</i>";
      return v[n] ? esc(v[n]) : `<span style="background:#ffe9a8">${esc(label(n))}</span>`;
    });
    this.root.querySelector("iframe").srcdoc = doc;
    const all = Object.values(v).every((x) => x);
    this.root.querySelector(".sign").disabled = !(all && this.inked);
  }
  // the pen: pointer events (a finger, a stylus, a mouse), in the canvas's own pixels
  pad(cv) {
    const g = cv.getContext("2d");
    this.ctx = g;
    this.wipe();
    let down = false;
    const at = (e) => { const b = cv.getBoundingClientRect(); return [(e.clientX - b.left) * W / b.width, (e.clientY - b.top) * H / b.height]; };
    cv.addEventListener("pointerdown", (e) => { down = true; cv.setPointerCapture(e.pointerId); g.beginPath(); g.moveTo(...at(e)); this.touched(); });
    cv.addEventListener("pointermove", (e) => {
      if (!down) return;
      g.lineTo(...at(e)); g.stroke();
      if (!this.inked) { this.inked = true; this.root.querySelector(".hint").hidden = true; this.show(); }
    });
    const up = () => { down = false; };
    cv.addEventListener("pointerup", up); cv.addEventListener("pointercancel", up);
  }
  wipe() {
    const g = this.ctx;
    g.fillStyle = "#fff"; g.fillRect(0, 0, W, H);
    g.strokeStyle = "#111"; g.lineWidth = 3; g.lineCap = "round"; g.lineJoin = "round";
    this.inked = false;
    const h = this.root.querySelector(".hint"); if (h) h.hidden = false;
    if (this.html !== undefined) this.show();
  }
  async sign() {
    const q = (x) => this.root.querySelector(x);
    q(".sign").disabled = true;
    this.say("signing…");
    const r = await call("/ui/visitor/sign", { fields: this.values(), signature: q("canvas").toDataURL("image/png") }).catch((e) => ({ error: String(e) }));
    if (r.error || !r.done) { this.fail(r.error || "not signed"); q(".sign").disabled = false; return; } // the ink and the fields stay: Sign again
    q(".form").hidden = true; q(".done").hidden = false;
    this.later(DONE_CLEAR);
  }
  // the next visitor: everything of this one gone, here and in the module
  next() {
    const q = (x) => this.root.querySelector(x);
    for (const i of this.root.querySelectorAll(".fields input")) i.value = "";
    this.wipe();
    q(".form").hidden = false; q(".done").hidden = true;
    clearTimeout(this.timer);
    call("/ui/visitor/clear").finally(() => this.load());
  }
  touched() { this.later(IDLE_CLEAR); }
  later(ms) { clearTimeout(this.timer); this.timer = setTimeout(() => this.next(), ms); }
  say(t) { const m = this.root.querySelector(".msg"); m.classList.remove("err"); m.textContent = t; }
  fail(why) {
    const m = this.root.querySelector(".msg");
    m.classList.add("err");
    m.innerHTML = `Please ask at reception.<div class="why">${esc(why)}</div>`;
  }
}
customElements.define("nina-visitor-card", NinaVisitorCard);
