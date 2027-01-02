package browsercmd

import (
	"fmt"
	"sort"
	"strings"

	"github.com/qiangli/coreutils/tool"
)

// subcommand documents ONE verb: its operands, its modes, and — the
// part that was missing and cost real time — its output contract.
//
// Fourteen subcommands used to share one help page that documented
// none of them: `diff <(browser tabs --help) <(browser --help)` was
// empty. `tabs`'s vocabulary and `screenshot`'s output contract could
// only be found by experiment, and both were found wrong.
type subcommand struct {
	Name string
	Args string
	One  string   // one-line summary
	Mode string   // which modes implement it
	Out  string   // the output contract: stream, encoding, envelope
	Body []string // detail lines
}

// guardHelp is the sensitive-input guard's contract, shown on the writing
// verbs. There is no flag that disables it.
var guardHelp = []string{
	"SENSITIVE-INPUT GUARD (every mode, every site, no opt-out): bashy refuses to",
	"type into a password field, an autocomplete username/password/one-time-code/cc-*",
	"field, or a field whose own name/id/label/aria/placeholder identifies ssn/tax id/ein/",
	"routing/bank account/card number/password/username — and refuses any SSN/ITIN, EIN, ABA",
	"routing number, Luhn card number, IBAN or bashy-vault secret as a value",
	"(type, select, eval, dispatch-event, clipboard write, navigate URL).",
	"A refusal asks the OPERATOR once, in a native dialog naming the site, the",
	"question and the reason: Enter it here / Use clipboard (bashy fills the field",
	"BY REFERENCE; the value never reaches the agent), I will type it myself (bashy",
	"focuses the field, the human types, then answers Done), Skip this question,",
	"or Stop; no answer = stop. The caller gets only the outcome:",
	"  guard:filled-by-human exit 0 | guard:human-typed exit 0 |",
	"  guard:skipped exit 4 | guard:stopped exit 5 | guard:fill-mismatch exit 6",
	"  (--json: outcome_class guard_filled_by_human|guard_human_typed|guard_skipped|",
	"  guard_stopped|guard_fill_mismatch, reason; data.ask_id when filled by reference)",
	"A fill by reference is VERIFIED where the value already is (the page): data.verified",
	"= match | mismatch, data.field_len, data.value_len — never the value, never a hash.",
	"A mismatch (the page rewrote, truncated or rejected it) is a failed fill: exit 6.",
	"A fill that could not run at all stops (exit 5, data.via fill-failed) with a",
	"value-free data.cause code (not-connected, tab-gone, not-found, refused, …).",
	"`browser type --from-ask <id> <target>` refills by reference with an answer the",
	"guard admitted for that same field, once; it never takes text.",
	"Several guarded values (a login's user, password, one-time code)? Ask once with",
	"a sheet instead of a dialog per field: list them as named secrets on ONE",
	"`browser copysheet` ({\"label\",\"secret\":NAME}), opened beside the form; the",
	"human enters them there (Remember, or held once). Then fill each with",
	"`browser type --from-sheet NAME <target>`: by reference, verified like",
	"--from-ask (data.via sheet), only on the site the sheet was opened beside",
	"(another site stops: from-sheet:other-site), a held-once entry only once.",
	"Read results pass through; password input values stay suppressed. Sensitive write",
	"and operator-answer records stay masked. Surrounding prose does not classify a field.",
}

var subcommands = map[string]subcommand{
	"status": {
		Name: "status", Args: "",
		One:  "report whether an action issued right now would reach a page",
		Mode: "solo, probe, live",
		Out:  "text `mode=… reachable=…`; --json emits a per-mode object (fields that do not apply to the mode are omitted, not defaulted)",
		Body: []string{
			"In live mode it reports the hub port, whether the extension is attached,",
			"its version against the required floor, and the driven tab — so an",
			"unreachable answer names which of those is missing.",
			"With --browser/--profile it reports that profile; `browser hub status`",
			"lists every profile the hub knows.",
		},
	},
	"stop": {
		Name: "stop", Args: "",
		One:  "end the persistent probe browser session",
		Mode: "probe",
		Out:  "text naming the stopped endpoint; --json emits {success,mode,stopped,probe_url}",
	},
	"navigate": {
		Name: "navigate", Args: "<url>",
		One:  "load a page and return its title/url/content",
		Mode: "solo, probe, live",
		Out:  "envelope with title, url, content",
	},
	"extract": {
		Name: "extract", Args: "[scope-selector]",
		One:  "list the page's interactive elements and text",
		Mode: "solo, probe, live",
		Out:  "envelope with content (page text), elements (numbered listing), total, truncated, viewport, and --json `data` = {viewport, elements[]} as typed data",
		Body: []string{
			"The [N] index is an ephemeral address from this extraction:",
			"`browser click --index N` uses that enumeration; stale index writes are refused.",
			"Rows include stable_id, label, selector and name. Keep stable_id opaque and",
			"reuse selector verbatim (including frame/shadow qualification).",
			"Hidden elements are omitted; --include-hidden keeps them and marks",
			"each `visible:false`, so \"absent\" and \"not displayed\" stay separable.",
			"`viewport` answers \"is a responsive breakpoint hiding this?\" without",
			"an eval that the page's CSP may forbid.",
		},
	},
	"click": {
		Name: "click", Args: "<selector> | <index> | --index N | --text STRING",
		One:  "click one element and report what it did",
		Mode: "solo, probe, live",
		Out:  "envelope with content=\"clicked: navigated\" | \"clicked: dialog\" | \"clicked: dom-changed\" | \"clicked: no-effect\" (data.effect names it); a click that resolves NOTHING is success:false with a reason",
		Body: []string{
			"All three address forms return the same envelope shape. A bare integer",
			"operand is an element index (no CSS selector is a bare integer), the",
			"same numbering `extract` prints.",
			"The outcome is OBSERVED within a bounded watch after the dispatch:",
			"navigated (including same-URL reload), dialog (native or DOM), dom-changed",
			"(the page changed after the click, or the clicked control did: a box",
			"ticked), or no-effect (the click landed and no change was seen).",
			"dom-changed does not say the click caused the change: a page can change",
			"by itself. no-effect is still success — the report is the result.",
		},
	},
	"text": {
		Name: "text", Args: "[selector] | [index] | --index N | --text STRING",
		One:  "read visible text without evaluating page script",
		Mode: "solo, probe, live",
		Out:  "envelope with content = the element's (or page's) rendered text; a password input reads as its name only, never its value",
		Body: []string{
			"With no target it reads the whole page (every frame in live mode).",
			"The shared selector syntax applies (CSS, xpath=, text=, label=, >>>,",
			"framecss:); a bare integer operand is an element index.",
			"Runs in the extension's isolated world (live) or a CDP isolated world",
			"(probe/solo) — nothing is compiled from a string, so a page whose",
			"Content-Security-Policy omits 'unsafe-eval' still answers where",
			"`eval` is refused. A read, never a write: the sensitive-input guard",
			"passes it through.",
		},
	},
	"type": {
		Name: "type", Args: "<selector> <text...> | --from-ask ID <selector> | --from-sheet NAME <selector>",
		One:  "focus an element and set its value",
		Mode: "solo, probe, live",
		Out:  "envelope with content=\"typed\"; a guarded field or value ends in content guard:filled-by-human or guard:human-typed (exit 0), guard:skipped (exit 4), guard:stopped (exit 5) or guard:fill-mismatch (exit 6, a by-reference fill the page did not keep), --json outcome_class guard_* + reason; a page that refuses scripting ends in copysheet:queued (exit 7); a site that does not allow an agent to fill it ends in siterule:sheet|api with the fix (exit 8, ask first: `bashy apps may-fill URL --json`)",
		Body: append(append([]string{}, guardHelp...), copySheetFallbackHelp...),
	},
	"select": {
		Name: "select", Args: "<selector> | <index> | --index N | --text LABEL  <option...>",
		One:  "pick an option in a dropdown, combobox, listbox or radio group",
		Mode: "live",
		Out:  "envelope with content=\"selected\" and data.selected; an option that is absent or does not stick is success:false naming what the widget shows; a page that refuses scripting ends in copysheet:queued (exit 7), a site that does not allow filling in siterule:sheet|api (exit 8), see `type --help`",
		Body: []string{
			"Works on a native <select>, a radio group (target the group or any member),",
			"and custom ARIA listboxes/comboboxes: opens the widget, types to filter when",
			"it is searchable, picks the option by name (exact > prefix > substring), then",
			"verifies. `extract` lists these widgets with their current value.",
			"The option text passes the sensitive-input value check (see `browser type --help`).",
		},
	},
	"eval": {
		Name: "eval", Args: "<javascript>",
		One:  "evaluate JavaScript in the page and return the value",
		Mode: "solo, probe, live",
		Out:  "envelope with data = the stringified value",
		Body: []string{
			"In live mode this compiles a string in the page's MAIN world, so a page",
			"whose Content-Security-Policy omits 'unsafe-eval' REFUSES it. That is a",
			"page policy, not a bashy limit — use `browser dispatch-event` instead,",
			"which fires a named event without compiling anything, or `browser text`",
			"to read visible text under the same policy.",
		},
	},
	"dispatch-event": {
		Name: "dispatch-event", Args: "<event-name> [--detail JSON] [--on window|document|<selector>]",
		One:  "fire a named DOM event without compiling a string",
		Mode: "solo, probe, live",
		Out:  "envelope with content=\"dispatched <name> on <target>\" and data {event,target,default_prevented}",
		Body: []string{
			"The remedy for `eval` under a strict CSP: nothing is compiled from a",
			"string, so no script-src directive applies. --detail is parsed as JSON",
			"into a CustomEvent detail (a non-JSON value is passed through as a string).",
		},
	},
	"wait-for-selector": {
		Name: "wait-for-selector", Args: "<selector>",
		One:  "block until an element is visible/attached/detached",
		Mode: "solo, probe, live",
		Out:  "envelope; success:false on timeout",
		Body: []string{"--timeout-ms sets the budget (default 5000); --state is visible|attached|detached."},
	},
	"screenshot": {
		Name: "screenshot", Args: "[path] | --output PATH | --base64",
		One:  "capture the DRIVEN tab as a PNG",
		Mode: "solo, probe, live",
		Out:  "by DEFAULT writes a PNG and prints only its path (envelope `path`). --base64 opts into inline base64 in `image`. --json `data` names the capture path taken (stitched_full_page vs full_page).",
		Body: []string{
			"The default is a file, not base64: an inline capture is ~200 KB of",
			"base64 and lands in an agent's context window unless every call is",
			"redirected defensively.",
			"The capture is of the tab every other subcommand drives, not of whatever",
			"is in the foreground, and it waits for a paint first (--settle-ms) so an",
			"image taken right after a click is not the pre-click frame.",
			"--full-page captures beyond the viewport AND stitches inner scroll",
			"areas tile by tile, so every panel appears at its full content height",
			"(rows below shift down). Page and panel positions are restored even",
			"when the stitch fails; a failed stitch is an explicit error, never",
			"a silent single capture (once panels exist that fallback would be",
			"missing rows below each panel's fold).",
		},
	},
	"cookies-get": {
		Name: "cookies-get", Args: "[name [domain]]",
		One:  "read cookies (HttpOnly included in live mode)",
		Mode: "solo, probe, live",
		Out:  "envelope with data = a JSON array of cookie objects",
	},
	"scroll": {
		Name: "scroll", Args: "[up|down] [amount] [selector] | --index N | --text STRING",
		One:  "scroll the page, or an inner panel around an element",
		Mode: "solo, probe, live",
		Out:  "envelope with content describing the new position (content names the panel for an addressed scroll)",
		Body: []string{
			"Without a target the window scrolls (default down 500; an amount alone",
			"means down). With one — a",
			"selector operand, --index N, --text, or --scope — the element's nearest",
			"scrollable ancestor moves instead, so a scroll meant for an inner panel",
			"never moves the window behind it.",
		},
	},
	"keyboard-press": {
		Name: "keyboard-press", Args: "<key>",
		One:  "send one key (\"Enter\", \"Tab\", \"Escape\", \"a\")",
		Mode: "solo, probe, live",
		Out:  "envelope with content",
	},
	"back": {
		Name: "back", Args: "",
		One:  "go back one history entry",
		Mode: "solo, probe, live",
		Out:  "envelope with the resulting page",
	},
	"tabs": {
		Name: "tabs", Args: "list | switch | new [url] | close",
		One:  "list and select tabs",
		Mode: "list: solo, probe, live · switch/new/close: live only",
		Out:  "envelope with content (human listing) and, under --json, data = a typed array of {index,id,title,url,active,driven}",
		Body: []string{
			"Address a tab with --url SUB or --title SUB rather than by index: an",
			"index captured at the start of a script is stale the moment any tab",
			"opens or closes. An ambiguous substring is an error listing the",
			"candidates, never a silent pick of the first.",
			"In live mode, --active addresses any action to the tab the human is",
			"looking at (the one marked active); several active tabs (one per",
			"window) is an error listing them.",
			"A bare integer operand is still accepted as a 1-based index.",
		},
	},
	"fetch": {
		Name: "fetch", Args: "<url>",
		One:  "plain HTTP GET (no browser) — `navigate` is the JS-executing form",
		Mode: "any",
		Out:  "the body on stdout; --json emits {url,status,status_code,headers,body,truncated}",
	},
	"hub": {
		Name: "hub", Args: "[pause|resume|status]",
		One:  "run the live-mode WebSocket hub in the foreground on --live-port (default 58082)",
		Mode: "live",
		Out:  "progress on stdout, diagnostics on stderr (this is the ONLY subcommand that logs)",
		Body: []string{
			"ONE hub (58082) reaches every browser and every browser profile: each",
			"profile's copy of the bashy live extension (0.15.0 or newer) connects to",
			"it when installed and says which browser it is. The hub numbers a",
			"browser's profiles 1, 2, 3 … in the order they first connect; a profile",
			"keeps its number.",
			"`browser hub status` lists the profiles with the flags that reach each:",
			"  chrome profile 2: connected — bashy browser --mode live --browser chrome --profile 2 tabs",
			"Name the one you mean on any live call: --browser brave|chrome|edge and",
			"--profile N (default 1). A call that names none goes to one profile",
			"(marked in `hub status`) and, when several are connected, says on",
			"stderr which it reached and how to name the others.",
			"`hub pause` / `hub resume` turn the hub off and on for every profile.",
			"An extension older than 0.15.0 connects one profile per browser, on",
			"that browser's own port (brave 58081, chrome 58082, edge 58084), after",
			"Connect is pressed in its popup; --browser still finds it there.",
		},
	},
	"beside": {
		Name: "beside", Args: "[--no-open] <view.html>",
		One:  "open an agent-made view (summary, poster-style digest, translation, notes) beside the original page",
		Mode: "any",
		Out:  "the view's served path on stdout; --json emits {success,path,opened,opened_as}",
		Body: []string{
			"The agent writes ONE self-contained HTML page (inline CSS, no external",
			"scripts) in whatever format suits the reader, e.g. a poster-style digest",
			"of a long article, a summary, a translation, notes or a comparison table.",
			"With a live hub and extension connected it opens in Chrome's split view",
			"beside the driven tab (opened_as split; else beside, else the file).",
			"Same mechanism as `copysheet`.",
		},
	},
	"copysheet": {
		Name: "copysheet", Args: "[--output PATH] [--no-open] <file.json|->",
		One:  "write a copy/paste page for a form bashy can read but not fill, and open it beside the live page",
		Mode: "any",
		Out:  "the page path on stdout; --json emits {success,path,fields,withheld,secrets,pending,opened}",
		Body: []string{
			"Prepare a form for a human: the agent reads the form and prepares every",
			"value, the human reviews and pastes. Use it on its own whenever the user",
			"wants to see or check the values first (a preview, even on a page bashy",
			"could fill), and it is what type/select fall back to on pages that refuse",
			"automation (the Chrome Web Store, chrome:// pages; see `type --help`).",
			"Input JSON: {\"title\",\"intro\",\"sections\":[{\"name\",\"fields\":[{\"label\",\"value\",\"note\",\"required\"}]}]}",
			"or a flat {\"fields\":[{\"section\",\"label\",\"value\",\"note\",\"required\"}]}.",
			"The page has one Copy button per field. Copied fields keep a green check",
			"mark, highlight the last copied field, show \"Copied\" then \"Copy again\",",
			"count progress (\"x of n copied\") and required fields left with links,",
			"survive reload (facts only, never values), and offer \"Start over\".",
			"Default path: the user cache dir, bashy/copysheet/<title>.html (0600).",
			"Guarded values are never written: a value the guard would refuse",
			"(SSN/ITIN, EIN, routing, card, IBAN) or a secret-labelled field",
			"(password, PIN, one-time code, CVV, API key, …) shows",
			"\"enter this yourself\" and is listed in withheld.",
			"Secrets by reference: a field {\"label\",\"secret\":NAME} names a value in",
			"the local-only sheet store ($BASHY_HOME/browser/sheet-secrets, 0600,",
			"never synced) instead of carrying it. The sheet holds the name only and",
			"shows a mask with Reveal (10 s) and Copy; on a click the hub returns the",
			"value to that page alone, and the clipboard is cleared after 30 s. The",
			"agent never sees the value: it is not in the file, the output or the hub",
			"log, and the hub redacts a served value ([guarded:sheet]) from anything",
			"it reads back. Needs the live hub (the file alone cannot reveal).",
			"A named secret with no stored value is listed in pending and shows an",
			"entry box: the human types it there, with Remember (kept in the store",
			"for later sheets) or without (held once, taken by the first fill by",
			"reference, gone after 15 min); bashy still gets only the name. Rerun",
			"with --json to see what is still pending. Threat model: yoke",
			"docs/browser-sheet-secrets.md.",
			"Opening: with a live hub and extension connected, the hub serves the",
			"sheet on an unguessable 127.0.0.1 URL and the extension opens it beside",
			"the driven tab, in Chrome's split view on Chrome 155+ (opened_as split),",
			"else as the adjacent tab (beside); without a hub the file opens (file).",
			"Tip: keep the sheet and the form side by side (split view) and paste",
			"down the page; check marks and required links track what is left.",
		},
	},
	"setup": {
		Name: "setup", Args: "[--no-open] [--unpacked] [live|probe|solo] [dir]",
		One:  "print/extract what a mode needs before first use",
		Mode: "any",
		Out:  "instructions on stdout",
	},
	"login": {
		Name: "login", Args: "<url> --success-url|--token-selector|--cookie",
		One:  "drive a login flow and print the resulting token/cookie/url",
		Mode: "solo, probe, live",
		Out:  "the captured value on stdout; --json emits {done,reason,token,cookie,url}",
		Body: []string{
			"A browser bashy launches is a fresh profile: no password manager, so",
			"the human often cannot sign in there. Prefer the human's own browser:",
			"ask them to open and sign in to the site in Edge or Chrome (live-mode",
			"extension installed), focus the tab and tell you to look; then act on",
			"it with --mode live --active (e.g. cookies-get NAME DOMAIN).",
			"Instead of telling you, they can press Shape in the extension popup:",
			"it sends you that tab and an optional note, and the message names the",
			"tab id to pass as --id.",
		},
	},
}

func subcommandNames() []string {
	names := make([]string, 0, len(subcommands))
	for n := range subcommands {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// printSubHelp renders one verb's page. Returns false when name is not
// a known subcommand, so the caller can fall through to the tool help.
func printSubHelp(rc *tool.RunContext, name string) bool {
	sc, ok := subcommands[name]
	if !ok {
		return false
	}
	fmt.Fprintf(rc.Out, "Usage: browser [--json] [--mode solo|probe|live] %s %s\n\n", sc.Name, sc.Args)
	fmt.Fprintf(rc.Out, "%s\n\n", sc.One)
	fmt.Fprintf(rc.Out, "Modes:  %s\n", sc.Mode)
	fmt.Fprintf(rc.Out, "Output: %s\n", sc.Out)
	if len(sc.Body) > 0 {
		fmt.Fprintln(rc.Out)
		for _, line := range sc.Body {
			fmt.Fprintf(rc.Out, "%s\n", line)
		}
	}
	fmt.Fprintf(rc.Out, "\nSee 'browser --help' for the global flags, or coreutils/docs/browser.md.\n")
	return true
}

// copySheetFallbackHelp documents the default fallback of type/select on a
// page the browser will not let anything script.
var copySheetFallbackHelp = []string{
	"",
	"PAGES THAT REFUSE SCRIPTING (the Chrome Web Store, chrome:// pages, other",
	"extensions' pages): bashy cannot type there, so instead of failing it queues",
	"the value on that page's copy sheet (`browser copysheet`), opens the sheet",
	"on the first queued field (it refreshes itself as more arrive), prints",
	"copysheet:queued and exits 7 (--json outcome_class copysheet_queued, path,",
	"tell_user). The agent does not retry: it queues the remaining fields the",
	"same way, then TELLS THE USER, in the words of tell_user, that it cannot",
	"fill the page and opened a page of values to copy and paste. Guarded values",
	"are never queued; their field says \"enter this yourself\".",
}

// unknownSubcommand names the valid set. An error that knows a verb is
// invalid knows what would have been valid; withholding it turns
// discovery into a guessing game.
func unknownSubcommand(name string) string {
	return fmt.Sprintf("unknown subcommand %q; expected one of: %s",
		name, strings.Join(subcommandNames(), ", "))
}
