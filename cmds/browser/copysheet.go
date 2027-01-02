package browsercmd

// `browser copysheet` — a prepared copy/paste page for a form bashy can read
// but not fill (Sprint 529, story S529.6). Some pages refuse every extension
// (the Chrome Web Store, many banks), so the agent prepares each field's
// value and the human pastes it: the sheet opens beside the live page, one
// Copy button per field that changes to "Copy again" after the first copy.
//
// Guard parity: a value the sensitive-input guard would refuse to type is
// never written to the sheet. Its field says "enter this yourself" and is
// reported as withheld, so an agent cannot stage a secret for pasting.
//
// Secrets by reference (S529.7): a field may name a secret instead of a
// value ({"label", "secret": NAME}). The sheet holds only the name; served
// by the live hub, it shows a mask with Reveal and Copy, and the hub returns
// the value from the local-only store to the page when the human clicks.
// Threat model: docs/browser-sheet-secrets.md.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/qiangli/coreutils/tool"
	"github.com/qiangli/yoke/pkg/browser/live"
	"github.com/qiangli/yoke/pkg/browser/wire"
	"github.com/qiangli/yoke/pkg/sensitive"
)

type copyField struct {
	Section  string `json:"section,omitempty"`
	Label    string `json:"label"`
	Value    string `json:"value"`
	Secret   string `json:"secret,omitempty"` // a sheet-store name, shown by reference
	Note     string `json:"note,omitempty"`
	Required bool   `json:"required,omitempty"`
}

type copySection struct {
	Name   string      `json:"name"`
	Fields []copyField `json:"fields"`
}

// copySheet is the input: either sections, or a flat fields list whose
// optional `section` groups them (in order of first appearance).
type copySheet struct {
	Title    string        `json:"title"`
	Intro    string        `json:"intro"`
	Sections []copySection `json:"sections"`
	Fields   []copyField   `json:"fields"`
}

type withheldField struct {
	Section string `json:"section,omitempty"`
	Label   string `json:"label"`
	Reason  string `json:"reason"`
}

// guardedLabel matches field labels the guard treats as secrets whatever the
// value looks like (a password has no checkable shape).
var guardedLabel = regexp.MustCompile(`(?i)\b(pass(word|phrase|code)|pin|one[- ]?time (code|password)|otp|security code|cvv|cvc|ssn|social security|card number|routing number|account number|secret|api[- ]?key|access token)\b`)

func readCopySheet(rc *tool.RunContext, src string) (*copySheet, error) {
	var r io.Reader
	if src == "-" {
		r = rc.In
	} else {
		p := src
		if !filepath.IsAbs(p) && rc.Dir != "" {
			p = filepath.Join(rc.Dir, p)
		}
		f, err := os.Open(p)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		r = f
	}
	var s copySheet
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("read %s: %w", src, err)
	}
	if len(s.Fields) > 0 {
		idx := map[string]int{}
		for _, f := range s.Fields {
			i, ok := idx[f.Section]
			if !ok {
				i = len(s.Sections)
				idx[f.Section] = i
				s.Sections = append(s.Sections, copySection{Name: f.Section})
			}
			s.Sections[i].Fields = append(s.Sections[i].Fields, f)
		}
		s.Fields = nil
	}
	n := 0
	for _, sec := range s.Sections {
		n += len(sec.Fields)
	}
	if n == 0 {
		return nil, fmt.Errorf("%s has no fields", src)
	}
	for _, sec := range s.Sections {
		for _, f := range sec.Fields {
			if f.Secret == "" {
				continue
			}
			if !live.ValidSheetSecretName(f.Secret) {
				return nil, fmt.Errorf("%s: field %q: invalid secret name %q (letters, digits, . _ -; up to 64)", src, f.Label, f.Secret)
			}
			if f.Value != "" {
				return nil, fmt.Errorf("%s: field %q: give a value or a secret, not both", src, f.Label)
			}
		}
	}
	if s.Title == "" {
		s.Title = "Copy sheet"
	}
	return &s, nil
}

// withhold blanks every value the guard would refuse and returns what it
// withheld (labels and reasons only, never the value).
func withhold(s *copySheet) []withheldField {
	var out []withheldField
	for i := range s.Sections {
		for j := range s.Sections[i].Fields {
			f := &s.Sections[i].Fields[j]
			if f.Secret != "" {
				continue // shown by reference, never by value
			}
			reason := ""
			if k := sensitive.CheckValue(f.Value); k != "" {
				reason = "value:" + k
			} else if guardedLabel.MatchString(f.Label) {
				reason = "field:label"
			}
			if reason != "" {
				f.Value = ""
				out = append(out, withheldField{Section: s.Sections[i].Name, Label: f.Label, Reason: reason})
			}
		}
	}
	return out
}

// sheetSecretsMetaName is live.SheetSecretsMeta (renderCopySheet's `live`
// parameter shadows the package name).
const sheetSecretsMetaName = live.SheetSecretsMeta

// sheetSecretNames lists the secret names a sheet shows, in order.
func sheetSecretNames(s *copySheet) []string {
	var out []string
	seen := map[string]bool{}
	for _, sec := range s.Sections {
		for _, f := range sec.Fields {
			if f.Secret != "" && !seen[f.Secret] {
				seen[f.Secret] = true
				out = append(out, f.Secret)
			}
		}
	}
	return out
}

func renderCopySheet(s *copySheet, withheld []withheldField, live bool) string {
	held := map[string]string{}
	for _, w := range withheld {
		held[w.Section+"\x00"+w.Label] = w.Reason
	}
	var b strings.Builder
	esc := html.EscapeString
	b.WriteString(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>`)
	b.WriteString(esc(s.Title))
	b.WriteString(`</title>`)
	if names := sheetSecretNames(s); len(names) > 0 {
		fmt.Fprintf(&b, `<meta name="%s" content="%s">`, sheetSecretsMetaName, esc(strings.Join(names, ",")))
	}
	if live {
		// A queued sheet grows while the agent works; reload to pick up new
		// fields (progress and scroll survive in browser storage).
		b.WriteString(`<meta http-equiv="refresh" content="3">`)
	}
	b.WriteString(`<style>
:root{--bg:#F6F5FA;--card:#FFFFFF;--ink:#1E1B2E;--mute:#4A4760;--acc:#6D4AFF;--ok:#2E7D32;--warn:#B3261E;--warn-bg:#FDECEA;--last-bg:#F3F0FF}
@media (prefers-color-scheme:dark){:root{--bg:#15131F;--card:#1E1B2E;--ink:#F2F0FA;--mute:#BDB8D6;--acc:#9C85FF;--ok:#7BC67E;--warn:#F2B8B5;--warn-bg:#3B1918;--last-bg:#292440}}
*{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--ink);font:15px/1.5 system-ui,-apple-system,"Segoe UI",sans-serif}
main{max-width:860px;margin:0 auto;padding:20px 16px 48px}h1{font-size:21px;margin:0 0 4px}.intro{color:var(--mute);margin:0 0 8px;white-space:pre-wrap}
.bar{background:var(--card);border-radius:10px;padding:10px 14px;margin:0 0 14px;box-shadow:0 1px 3px #0002}
.bar-top{display:flex;flex-wrap:wrap;align-items:center;gap:8px 12px}
.progress{font-weight:600;font-size:14px;font-variant-numeric:tabular-nums}
.req-status{font-size:13px;color:var(--mute)}.req-status.all-done{color:var(--ok);font-weight:600}
.reset{margin-left:auto;padding:4px 10px;font-size:13px}
.req-links{display:flex;flex-wrap:wrap;gap:6px;margin-top:8px}.req-links[hidden],.req-status[hidden],.reset[hidden]{display:none}
.req-links a{display:inline-block;padding:2px 9px;border-radius:999px;font-size:13px;color:var(--acc);border:1px solid var(--acc);text-decoration:none}
.req-links a:hover{background:var(--last-bg)}
.status{margin:6px 0 0;font-size:13px;color:var(--mute);min-height:1.3em}
.status.err{color:var(--warn);background:var(--warn-bg);padding:6px 10px;border-radius:6px;font-weight:600}
h2{font-size:16px;margin:24px 0 6px;color:var(--acc)}
.f{background:var(--card);border-radius:10px;padding:10px 14px;margin:8px 0;box-shadow:0 1px 3px #0002;border-left:4px solid transparent;scroll-margin-top:16px}
.f.done{border-left-color:var(--ok)}
.f.last{background:var(--last-bg);box-shadow:0 0 0 2px var(--acc),0 2px 8px #0002}
.h{display:flex;justify-content:space-between;align-items:center;gap:10px;flex-wrap:wrap}
.lbl{display:flex;align-items:center;flex-wrap:wrap;gap:6px;min-width:0}.h b{overflow-wrap:anywhere}
.mark{display:none;align-items:center;justify-content:center;width:1.25em;height:1.25em;border-radius:999px;background:var(--ok);color:#fff;font-size:12px;font-weight:700;line-height:1;flex:none}
.done .mark{display:inline-flex}
.req-tag{font-size:11px;font-weight:600;color:var(--mute);border:1px solid currentColor;border-radius:999px;padding:0 6px}
.done .req-tag{display:none}
.last-tag{display:none;font-size:11px;font-weight:600;padding:1px 7px;border-radius:999px;background:var(--acc);color:#fff}
.last .last-tag{display:inline-block}
pre{white-space:pre-wrap;overflow-wrap:anywhere;font:14px/1.5 system-ui,sans-serif;margin:6px 0 0;user-select:all}.note{color:var(--mute);font-size:13px;margin-top:4px}
.held{color:var(--warn);font-size:14px;margin-top:6px}.btns{display:flex;gap:6px}.entry{display:flex;flex-wrap:wrap;gap:8px;align-items:center;margin-top:6px}.entry[hidden]{display:none}.sv{flex:1 1 220px;min-width:0;padding:6px 8px;border-radius:6px;border:1px solid var(--mute);background:var(--bg);color:var(--ink);font:inherit}.rm{color:var(--mute);font-size:13px}
button{flex:none;border:0;border-radius:6px;background:var(--acc);color:#fff;padding:6px 14px;font:inherit;cursor:pointer}button.ok{background:var(--ok);color:#fff}
button.ghost{background:transparent;color:var(--acc);box-shadow:inset 0 0 0 1px var(--acc)}
.done .copy:not(.ok){background:transparent;color:var(--acc);box-shadow:inset 0 0 0 1.5px var(--acc)}
.f:focus-visible,button:focus-visible,a:focus-visible{outline:2px solid var(--acc);outline-offset:2px}
</style></head><body><main><h1>`)
	b.WriteString(esc(s.Title))
	b.WriteString(`</h1>`)
	if s.Intro != "" {
		fmt.Fprintf(&b, `<p class="intro">%s</p>`, esc(s.Intro))
	}
	b.WriteString(`<div class="bar" id="bar"><div class="bar-top"><span class="progress" id="progress"></span><span class="req-status" id="req-status" hidden></span><button type="button" class="ghost reset" id="start-over" hidden>Start over</button></div><div class="req-links" id="req-links" hidden></div><p class="status" id="status" role="status" aria-live="polite" aria-atomic="true"></p></div>`)
	n, fid := 0, 0
	seenKeys := map[string]int{}
	for _, sec := range s.Sections {
		if sec.Name != "" {
			fmt.Fprintf(&b, `<h2>%s</h2>`, esc(sec.Name))
		}
		for _, f := range sec.Fields {
			baseKey := f.Label
			if sec.Name != "" {
				baseKey = sec.Name + "\x1f" + f.Label
			}
			seenKeys[baseKey]++
			key := baseKey
			if seenKeys[baseKey] > 1 {
				key = fmt.Sprintf("%s#%d", baseKey, seenKeys[baseKey])
			}
			reqAttr, reqTag := "", ""
			if f.Required {
				reqAttr = ` data-required`
				reqTag = `<span class="req-tag">Required</span>`
			}
			if f.Secret != "" {
				fmt.Fprintf(&b, `<div class="f" id="f-%d" tabindex="-1" data-secret="%s" data-k="%s"%s><div class="h"><span class="lbl"><b data-label>%s</b><span class="mark" aria-hidden="true">✓</span>%s<span class="last-tag" aria-hidden="true">Last copied</span></span><span class="btns"><button type="button" class="ghost" data-act="reveal">Reveal</button><button type="button" class="copy" data-act="copy" aria-label="Copy %s">Copy</button></span></div><pre class="mask">••••••••</pre><div class="entry" hidden><input type="password" class="sv" autocomplete="off" spellcheck="false" aria-label="%s"><label class="rm"><input type="checkbox" class="remember"> Remember on this computer</label><button type="button" data-act="save">Save</button></div><div class="note sx">Secret <code>%s</code>: shown on Reveal, never stored in this page.</div>`, fid, esc(f.Secret), esc(key), reqAttr, esc(f.Label), reqTag, esc(f.Label), esc(f.Label), esc(f.Secret))
				fid++
			} else if reason, ok := held[sec.Name+"\x00"+f.Label]; ok {
				fmt.Fprintf(&b, `<div class="f"><div class="h"><b>%s</b></div><div class="held">Enter this yourself: bashy does not prepare guarded values (%s).</div>`, esc(f.Label), esc(reason))
			} else {
				fmt.Fprintf(&b, `<div class="f" id="f-%d" tabindex="-1" data-copy data-k="%s"%s><div class="h"><span class="lbl"><b data-label>%s</b><span class="mark" aria-hidden="true">✓</span>%s<span class="last-tag" aria-hidden="true">Last copied</span></span><button type="button" class="copy" data-i="%d" aria-label="Copy %s">Copy</button></div><pre class="val" id="v%d">%s</pre>`, fid, esc(key), reqAttr, esc(f.Label), reqTag, n, esc(f.Label), n, esc(f.Value))
				n++
				fid++
			}
			if f.Note != "" {
				fmt.Fprintf(&b, `<div class="note">%s</div>`, esc(f.Note))
			}
			b.WriteString(`</div>`)
		}
	}
	b.WriteString(`</main><script>
const KEY='bashy-copysheet:'+location.pathname;
function load(){try{const raw=JSON.parse(localStorage.getItem(KEY)||'{}');if(raw&&typeof raw==='object'&&raw.copied&&typeof raw.copied==='object')return {copied:raw.copied,last:typeof raw.last==='string'?raw.last:''};}catch(e){}return {copied:{},last:''};}
function save(d){try{if(!d.last&&Object.keys(d.copied).length===0)localStorage.removeItem(KEY);else localStorage.setItem(KEY,JSON.stringify({copied:d.copied,last:d.last}));}catch(e){}}
const state=load();
try{const y=sessionStorage.getItem(KEY+':y');if(y)scrollTo(0,+y);addEventListener('scroll',()=>sessionStorage.setItem(KEY+':y',scrollY))}catch(e){}
const fields=Array.from(document.querySelectorAll('[data-copy],[data-secret]'));
const total=fields.length;
const feedbackTimers=new WeakMap();
const statusEl=document.getElementById('status');
const progressEl=document.getElementById('progress');
const reqStatusEl=document.getElementById('req-status');
const reqLinksEl=document.getElementById('req-links');
const startOverBtn=document.getElementById('start-over');
function fieldLabel(f){const el=f.querySelector('[data-label]');return el?el.textContent.trim():f.dataset.k;}
function setBtnLabel(btn,text,label){btn.textContent=text;btn.setAttribute('aria-label',text==='Copy'?'Copy '+label:text==='Copied'?'Copied '+label:'Copy '+label+' again');}
function markDone(f){f.classList.add('done');const btn=f.querySelector('.copy');btn.classList.remove('ok');setBtnLabel(btn,'Copy again',fieldLabel(f));}
function applyLast(){fields.forEach(f=>f.classList.toggle('last',!!state.last&&f.dataset.k===state.last&&f.classList.contains('done')));}
function updateSummary(){
 const doneCount=fields.filter(f=>f.classList.contains('done')).length;
 progressEl.textContent=doneCount+' of '+total+' copied';
 startOverBtn.hidden=doneCount===0;
 const reqFields=fields.filter(f=>f.hasAttribute('data-required'));
 const reqLeft=reqFields.filter(f=>!f.classList.contains('done'));
 reqLinksEl.textContent='';
 if(reqFields.length===0){reqStatusEl.hidden=true;reqLinksEl.hidden=true;reqStatusEl.classList.remove('all-done');return doneCount;}
 reqStatusEl.hidden=false;
 if(reqLeft.length===0){reqStatusEl.textContent='All required fields copied.';reqStatusEl.classList.add('all-done');reqLinksEl.hidden=true;}
 else{reqStatusEl.textContent=reqLeft.length+' required left:';reqStatusEl.classList.remove('all-done');reqLinksEl.hidden=false;
  reqLeft.forEach(f=>{const a=document.createElement('a');a.href='#'+f.id;a.textContent=fieldLabel(f);reqLinksEl.appendChild(a);});}
 return doneCount;
}
function announce(msg,isErr){statusEl.textContent=msg;statusEl.classList.toggle('err',!!isErr);}
function copied(btn){
 const f=btn.closest('.f'),k=f.dataset.k,label=fieldLabel(f);
 f.classList.add('done');state.copied[k]=true;state.last=k;save(state);applyLast();
 const doneCount=updateSummary();
 btn.classList.add('ok');setBtnLabel(btn,'Copied',label);
 announce(label+' copied, '+doneCount+' of '+total,false);
 clearTimeout(feedbackTimers.get(btn));
 feedbackTimers.set(btn,setTimeout(()=>markDone(f),1500));
}
function copyRefused(label){announce('Clipboard refused; '+label+' was not marked copied. Use Copy from your browser\u2019s Edit menu if selected.',true);}
async function copyFieldText(f,btn){
 const valEl=f.querySelector('.val,pre'),text=valEl.textContent,label=fieldLabel(f);
 if(navigator.clipboard&&navigator.clipboard.writeText){try{await navigator.clipboard.writeText(text);copied(btn);return;}catch(_){}}
 try{const range=document.createRange();range.selectNodeContents(valEl);const sel=window.getSelection();sel.removeAllRanges();sel.addRange(range);
  if(!document.execCommand('copy'))throw new Error('refused');sel.removeAllRanges();copied(btn);}catch(_){copyRefused(label);}
}
startOverBtn.addEventListener('click',()=>{
 state.copied={};state.last='';save(state);
 fields.forEach(f=>{f.classList.remove('done','last');const btn=f.querySelector('.copy');clearTimeout(feedbackTimers.get(btn));btn.classList.remove('ok');setBtnLabel(btn,'Copy',fieldLabel(f));});
 updateSummary();announce('Cleared copy marks, 0 of '+total+' copied',false);
});
fields.forEach(f=>{if(state.copied[f.dataset.k])markDone(f);});
applyLast();
updateSummary();
// Secrets by reference: the value comes from the bashy hub on a click and is
// never kept in this page (storage keeps only the copied fact, never a value).
async function hub(body){if(location.protocol!=='http:')throw new Error('Open this sheet through bashy (the browser hub) to use secrets.');
 const r=await fetch(location.pathname+'/secret',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(body),cache:'no-store'});
 const j=await r.json().catch(()=>({}));if(!r.ok)throw new Error(j.error||('hub refused: '+r.status));return j;}
// A named secret with no stored value asks the human for it (S529.8):
// Remember keeps it on this computer; otherwise bashy holds it once.
document.querySelectorAll('[data-secret]').forEach(async f=>{try{const j=await hub({op:'status',name:f.dataset.secret});
 if(!j.stored){f.classList.add('ask');f.querySelector('pre').hidden=true;f.querySelector('.entry').hidden=false;f.dataset.site=j.site||'';f.querySelector('.sx').textContent='Enter it here: bashy gets only the name '+f.dataset.secret+', never the value.'+(j.site?' It can fill '+j.site+' only.':'');}}catch(_){}});
let lastSecret=0;
document.addEventListener('click',async e=>{const btn=e.target.closest('[data-secret] button');if(!btn)return;
 const f=btn.closest('[data-secret]'),pre=f.querySelector('pre'),note=f.querySelector('.sx'),inp=f.querySelector('.sv');
 try{const ask=f.classList.contains('ask');
  if(btn.dataset.act==='save'){if(!inp.value)throw new Error('Type the value first.');
   const remember=f.querySelector('.remember').checked;const j=await hub({op:'put',name:f.dataset.secret,value:inp.value,remember});
   const for_=f.dataset.site?' for '+f.dataset.site:'';note.style.color='';note.textContent=remember?'Saved on this computer as '+f.dataset.secret+for_+'; later sheets can show it.':'Held once for bashy as '+f.dataset.secret+for_+' (not remembered).';return;}
  if(btn.dataset.act==='reveal'){if(ask){inp.type=inp.type==='password'?'text':'password';if(inp.type==='text')setTimeout(()=>{inp.type='password'},10000);return;}
   const v=(await hub({name:f.dataset.secret})).value;pre.textContent=v;pre.classList.remove('mask');setTimeout(()=>{pre.textContent='••••••••';pre.classList.add('mask')},10000);return;}
  const v=ask?inp.value:(await hub({name:f.dataset.secret})).value;if(!v)throw new Error('Nothing to copy yet.');
  const mine=++lastSecret;
  try{if(!navigator.clipboard||!navigator.clipboard.writeText)throw new Error('Clipboard refused');await navigator.clipboard.writeText(v);}
  catch(_){const msg='Clipboard refused; '+fieldLabel(f)+' was not marked copied.';note.textContent=msg;note.style.color='var(--warn)';announce(msg,true);return;}
  copied(btn);
  // Clear the clipboard after 30 s if it still holds the value.
  setTimeout(async()=>{if(mine!==lastSecret)return;try{if((await navigator.clipboard.readText())!==v)return}catch(_){}try{await navigator.clipboard.writeText('')}catch(_){}},30000);
 }catch(err){note.textContent=err.message;note.style.color='var(--warn)';}});
document.addEventListener('click',e=>{const btn=e.target.closest('[data-copy] .copy');if(!btn)return;
 copyFieldText(btn.closest('.f'),btn);});
</script></body></html>
`)
	return b.String()
}

func copySheetSlug(title string) string {
	slug := strings.Trim(regexp.MustCompile(`[^a-z0-9]+`).ReplaceAllString(strings.ToLower(title), "-"), "-")
	if slug == "" {
		slug = "copysheet"
	}
	return slug
}

// browserCopySheet handles `bashy browser copysheet FILE|-`.
func browserCopySheet(rc *tool.RunContext, args []string, out string, port int, noOpen, asJSON bool) int {
	if len(args) != 1 {
		fmt.Fprintln(rc.Err, "browser copysheet: want exactly one operand: a JSON file, or - for stdin")
		return 2
	}
	s, err := readCopySheet(rc, args[0])
	if err != nil {
		fmt.Fprintf(rc.Err, "browser copysheet: %v\n", err)
		return 1
	}
	withheld := withhold(s)
	if out == "" {
		out = filepath.Join(copySheetDir(), copySheetSlug(s.Title)+".html")
	} else if !filepath.IsAbs(out) && rc.Dir != "" {
		out = filepath.Join(rc.Dir, out)
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		fmt.Fprintf(rc.Err, "browser copysheet: %v\n", err)
		return 1
	}
	if err := os.WriteFile(out, []byte(renderCopySheet(s, withheld, false)), 0o600); err != nil {
		fmt.Fprintf(rc.Err, "browser copysheet: %v\n", err)
		return 1
	}
	fields := 0
	for _, sec := range s.Sections {
		fields += len(sec.Fields)
	}
	openedAs := ""
	if !noOpen {
		openedAs = openSheet(port, out)
	}
	opened := openedAs != ""
	if asJSON {
		if withheld == nil {
			withheld = []withheldField{}
		}
		secrets := sheetSecretNames(s)
		if secrets == nil {
			secrets = []string{}
		}
		pending := []string{}
		for _, n := range secrets {
			if !live.SheetSecretStored(n) {
				pending = append(pending, n)
			}
		}
		return writeJSON(rc, map[string]any{"success": true, "path": out, "fields": fields, "withheld": withheld, "secrets": secrets, "pending": pending, "opened": opened, "opened_as": openedAs})
	}
	fmt.Fprintln(rc.Out, out)
	for _, w := range withheld {
		fmt.Fprintf(rc.Err, "browser copysheet: withheld %q (%s): the human enters it\n", w.Label, w.Reason)
	}
	if names := sheetSecretNames(s); len(names) > 0 && openedAs != "split" && openedAs != "beside" {
		fmt.Fprintf(rc.Err, "browser copysheet: secrets %s reveal and copy only when the sheet is served by the live hub (bashy browser hub)\n", strings.Join(names, ", "))
	}
	return 0
}

// copySheetDir is where sheets are written by default. A variable only so
// tests can point it at a temp dir.
var copySheetDir = live.SheetDir

// ExitCopySheetQueued is the exit status of a type/select that bashy could
// not perform because the page refuses scripting, so it queued the value on
// the page's copy sheet for the human to paste.
const ExitCopySheetQueued = 7

// unscriptablePage reports a failure caused by the browser refusing to let
// any extension or script touch the page (the Chrome Web Store, chrome://
// pages, other extensions' pages): retrying cannot help, a human must paste.
func unscriptablePage(msg string) bool {
	m := strings.ToLower(msg)
	for _, s := range []string{"cannot be scripted", "cannot access a chrome", "cannot access contents of", "chrome-extension://"} {
		if strings.Contains(m, s) {
			return true
		}
	}
	return false
}

// drivenTabURL asks the backend which page the actions run against.
func drivenTabURL(ctx context.Context, c urlReader) string {
	res, err := c.Execute(ctx, wire.Action{Type: wire.ActionTabs})
	if err != nil || res == nil || res.Data == "" {
		return ""
	}
	var tabs []struct {
		URL    string `json:"url"`
		Driven bool   `json:"driven"`
	}
	if json.Unmarshal([]byte(res.Data), &tabs) != nil {
		return ""
	}
	for _, t := range tabs {
		if t.Driven {
			return t.URL
		}
	}
	return ""
}

// queueCopyField is the default fallback for a type/select the page refused:
// the value goes onto that page's copy sheet (opened on its first field and
// refreshing itself after), and the caller learns the human must paste it.
func queueCopyField(rc *tool.RunContext, ctx context.Context, c urlReader, a wire.Action, cause string, port int, noOpen, asJSON bool) (int, bool) {
	if (a.Type != wire.ActionType && a.Type != wire.ActionSelect) || !unscriptablePage(cause) {
		return 0, false
	}
	label := a.Selector
	switch {
	case label == "" && a.MatchText != "":
		label = a.MatchText
	case label == "" && a.ElementID > 0:
		label = fmt.Sprintf("element %d", a.ElementID)
	}
	page := drivenTabURL(ctx, c)
	key := page
	if i := strings.IndexAny(key, "?#"); i >= 0 {
		key = key[:i]
	}
	key = strings.TrimPrefix(strings.TrimPrefix(key, "https://"), "http://")
	if key == "" {
		key = "page"
	}
	dir := copySheetDir()
	base := filepath.Join(dir, "queue-"+copySheetSlug(key))
	var s copySheet
	if b, err := os.ReadFile(base + ".json"); err == nil {
		_ = json.Unmarshal(b, &s)
	}
	fresh := len(s.Fields) == 0
	if fresh {
		s.Title = "Paste into " + key
		s.Intro = "bashy cannot fill this page (the browser does not let extensions script it). Copy each value into the field with the same label on " + page
	}
	replaced := false
	for i := range s.Fields {
		if s.Fields[i].Label == label {
			s.Fields[i].Value, replaced = a.Text, true
		}
	}
	if !replaced {
		s.Fields = append(s.Fields, copyField{Label: label, Value: a.Text})
	}
	// Persist the queue with guarded values already blanked: the secret
	// never reaches disk, not even in the queue file.
	view := copySheet{Title: s.Title, Intro: s.Intro, Sections: []copySection{{Fields: append([]copyField(nil), s.Fields...)}}}
	withheld := withhold(&view)
	s.Fields = view.Sections[0].Fields
	if err := os.MkdirAll(dir, 0o755); err == nil {
		if b, err := json.Marshal(s); err == nil {
			_ = os.WriteFile(base+".json", b, 0o600)
		}
		_ = os.WriteFile(base+".html", []byte(renderCopySheet(&view, withheld, true)), 0o600)
	}
	path := base + ".html"
	if fresh && !noOpen {
		openSheet(port, path)
	}
	held := len(withheld) > 0 && withheld[len(withheld)-1].Label == label
	tell := copySheetTellUser(path)
	if asJSON {
		_ = writeJSON(rc, map[string]any{
			"success": false, "content": "copysheet:queued", "outcome_class": "copysheet_queued",
			"path": path, "url": page, "label": label, "withheld": held, "error": cause,
			"tell_user": tell,
		})
		return ExitCopySheetQueued, true
	}
	fmt.Fprintln(rc.Out, "copysheet:queued")
	fmt.Fprintf(rc.Err, "browser: this page cannot be scripted; queued %q on the copy sheet: %s\n", label, path)
	fmt.Fprintf(rc.Err, "browser: tell the user: %s\n", tell)
	return ExitCopySheetQueued, true
}

// copySheetTellUser is the sentence an agent relays to its human when a
// field was queued instead of filled: the agent does not retry, it hands
// over (the user asked it to fill the form and is waiting).
func copySheetTellUser(path string) string {
	return "I can't fill this page: the browser doesn't let extensions or automation type into it. " +
		"I opened a page with each value ready (" + path + "); keep it beside the form and use its Copy buttons to paste each value into the field with the same label."
}

// openSheetBeside asks the live hub to serve the sheet and the extension to
// open it beside the driven tab (split view on Chrome 155+). It returns
// "split" or "beside"; an error means no hub, no extension, or an extension
// too old for open_beside, and the caller opens the file instead.
func openSheetBeside(port int, path string) (string, error) {
	if port <= 0 {
		return "", fmt.Errorf("no live hub port")
	}
	client := &http.Client{Timeout: 10 * time.Second}
	post := func(endpoint string, body any, out any) error {
		b, _ := json.Marshal(body)
		resp, err := client.Post(live.HubURL(port, endpoint), "application/json", bytes.NewReader(b))
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("%s: %s", endpoint, resp.Status)
		}
		return json.NewDecoder(resp.Body).Decode(out)
	}
	var reg struct {
		URL string `json:"url"`
	}
	if err := post("/sheet", map[string]string{"path": path}, &reg); err != nil || reg.URL == "" {
		return "", fmt.Errorf("hub does not serve sheets: %v", err)
	}
	var disp struct {
		Result struct {
			Split bool `json:"split"`
		} `json:"result"`
		Error string `json:"error"`
	}
	if err := post("/dispatch", map[string]any{"method": "open_beside", "params": map[string]any{"url": reg.URL}}, &disp); err != nil {
		return "", err
	}
	if disp.Error != "" {
		return "", fmt.Errorf("%s", disp.Error)
	}
	if disp.Result.Split {
		return "split", nil
	}
	return "beside", nil
}

// openSheet opens a written sheet the best way available: beside the driven
// tab through the live hub, else the file in Chrome. It returns how it was
// opened ("split", "beside", "file") or "" when nothing opened.
func openSheet(port int, path string) string {
	if how, err := hooks.openBeside(port, path); err == nil {
		return how
	}
	fileURL := filepath.ToSlash(path)
	if !strings.HasPrefix(fileURL, "/") {
		fileURL = "/" + fileURL // C:/x -> /C:/x
	}
	if hooks.openURL("file://"+fileURL) == nil {
		return "file"
	}
	return ""
}

// browserBeside handles `bashy browser beside FILE.html` (S529.12): any
// agent-made view (a summary, a poster-style digest, a translation, notes)
// opened beside the original page. The file is copied into the sheet dir so
// the live hub may serve it, then opened like a copy sheet: Chrome split
// view next to the driven tab, else the adjacent tab, else the file.
func browserBeside(rc *tool.RunContext, args []string, port int, noOpen, asJSON bool) int {
	if len(args) != 1 {
		fmt.Fprintln(rc.Err, "browser beside: want exactly one operand: an .html file")
		return 2
	}
	src := args[0]
	if !filepath.IsAbs(src) && rc.Dir != "" {
		src = filepath.Join(rc.Dir, src)
	}
	ext := strings.ToLower(filepath.Ext(src))
	if ext != ".html" && ext != ".htm" {
		fmt.Fprintln(rc.Err, "browser beside: the view must be a self-contained .html page")
		return 2
	}
	b, err := os.ReadFile(src)
	if err != nil {
		fmt.Fprintf(rc.Err, "browser beside: %v\n", err)
		return 1
	}
	dir := copySheetDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintf(rc.Err, "browser beside: %v\n", err)
		return 1
	}
	out := filepath.Join(dir, "view-"+copySheetSlug(strings.TrimSuffix(filepath.Base(src), filepath.Ext(src)))+".html")
	if err := os.WriteFile(out, b, 0o600); err != nil {
		fmt.Fprintf(rc.Err, "browser beside: %v\n", err)
		return 1
	}
	openedAs := ""
	if !noOpen {
		openedAs = openSheet(port, out)
	}
	if asJSON {
		return writeJSON(rc, map[string]any{"success": true, "path": out, "opened": openedAs != "", "opened_as": openedAs})
	}
	fmt.Fprintln(rc.Out, out)
	return 0
}
