package server

import (
	"os/exec"
	"testing"
)

func TestStudioRetargetsFallbackPoolRefs(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required to exercise the Studio script")
	}
	const script = `
const fs = require('fs'), vm = require('vm'), assert = require('assert');
const html = fs.readFileSync(process.argv[1], 'utf8');
const source = html.match(/<script>([\s\S]*?)<\/script>/)[1].replace(/\binit\(\);\s*$/, '');
let removed = 0;
const box = { value: 'Paid/m1\npaid/org/m2\nfree/m1' }, gone = { value: 'paid/m1' };
const card = (ta) => ({ querySelector: () => ta, remove: () => { removed++; } });
const host = { querySelectorAll: () => [card(box), card(gone)] };
const ctx = { console, setInterval: () => {}, document: { querySelector: (s) => s === '#rt-fallback-pools-list' ? host : null } };
vm.runInNewContext(source + '\nglobalThis.test = { state, renameProviderInPools, renameModelInPools, removeFromPools };', ctx);
const { state, renameProviderInPools, renameModelInPools, removeFromPools } = ctx.test;
const pools = () => JSON.parse(JSON.stringify(state.config.routing.fallbackPools));
state.config = { routing: { fallbackPools: { a: { models: ['paid/m1', 'paid/org/m2', 'free/m1'] }, b: { models: ['paid/m1'] } } } };

renameProviderInPools('paid', 'pro');
assert.strictEqual(box.value, 'pro/m1\npro/org/m2\nfree/m1');
assert.deepStrictEqual(pools().a.models, ['pro/m1', 'pro/org/m2', 'free/m1']);
renameModelInPools('pro', 'm1', 'm9');
assert.strictEqual(box.value, 'pro/m9\npro/org/m2\nfree/m1');
assert.strictEqual(gone.value, 'pro/m9');
removeFromPools('pro', 'm9');
assert.strictEqual(box.value, 'pro/org/m2\nfree/m1');
assert.strictEqual(removed, 1, 'a pool left empty is dropped');
assert.deepStrictEqual(Object.keys(pools()), ['a']);
removeFromPools('pro');
assert.deepStrictEqual(pools().a.models, ['free/m1']);
`
	cmd := exec.Command(node, "-e", script, "../../plugin/sidecars/byom_studio/ui.html")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Studio pool refs: %v\n%s", err, out)
	}
}
