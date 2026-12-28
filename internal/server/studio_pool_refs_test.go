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

// Go accepts provider and model IDs that differ only in case, the router matches
// refs ignoring case (first enabled entry wins), and the Studio holds exact
// duplicates while an ID is being edited. None may move another entry's refs.
const check = (name, providers, models, op, want) => {
  state.config = { providers, routing: { fallbackPools: { a: { models: [...models] } } } };
  box.value = ''; gone.value = '';
  op();
  assert.deepStrictEqual(pools().a.models, want, name);
};
const p = (id, ...ids) => ({ id, enabled: true, models: ids.map((m) => ({ id: m, enabled: true })) });
const off = (entry) => ({ ...entry, enabled: false });

check('rename case twin', [p('Paid', 'm1'), p('pro', 'm2')], ['Paid/m1', 'paid/m2', 'Paid/unlisted'],
  () => renameProviderInPools('paid', 'pro'), ['Paid/m1', 'pro/m2', 'Paid/unlisted']);
check('remove case twin', [p('Paid', 'm1')], ['Paid/m1', 'paid/m2', 'Paid/unlisted'],
  () => removeFromPools('paid'), ['Paid/m1', 'Paid/unlisted']);
check('rename without twin ignores case', [p('pro', 'm1')], ['PAID/m1'],
  () => renameProviderInPools('paid', 'pro'), ['pro/m1']);
check('case-only rename', [p('Paid', 'm1')], ['paid/m1'],
  () => renameProviderInPools('paid', 'Paid'), ['Paid/m1']);
check('rename the twin the router picks', [p('pro', 'm1'), p('paid', 'm1')], ['paid/m1'],
  () => renameProviderInPools('Paid', 'pro'), ['pro/m1']);
check('disabled twin does not claim the ref', [off(p('Paid', 'm1')), p('pro', 'm1')], ['paid/m1'],
  () => renameProviderInPools('paid', 'pro'), ['pro/m1']);
check('rename away from a colliding ID', [p('y', 'm1'), p('paid', 'm1')], ['paid/m1'],
  () => renameProviderInPools('paid', 'y'), ['paid/m1']);
check('remove an entry with a colliding ID', [p('paid', 'm1')], ['paid/m1', 'paid/m2'],
  () => removeFromPools('paid'), ['paid/m1', 'paid/m2']);
check('rename model under a colliding provider', [p('paid', 'm1'), p('paid', 'm9')], ['paid/m1'],
  () => renameModelInPools('paid', 'm1', 'm9'), ['paid/m1']);
check('remove model under a colliding provider', [p('paid', 'm1'), p('paid')], ['paid/m1'],
  () => removeFromPools('paid', 'm1'), ['paid/m1']);
check('rename away from a colliding model ID', [p('p', 'm9', 'm1')], ['p/m1'],
  () => renameModelInPools('p', 'm1', 'm9'), ['p/m1']);
check('rename case-twin model', [p('p', 'M1', 'm9')], ['p/m1'],
  () => renameModelInPools('p', 'm1', 'm9'), ['p/m1']);
check('remove case-twin model', [p('p', 'M1')], ['p/m1'],
  () => removeFromPools('p', 'm1'), ['p/m1']);
check('case-twin provider keeps its model', [p('Paid', 'm1'), p('paid', 'm9')], ['Paid/m1'],
  () => renameModelInPools('paid', 'm1', 'm9'), ['Paid/m1']);
`
	cmd := exec.Command(node, "-e", script, "../../plugin/sidecars/byom_studio/ui.html")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Studio pool refs: %v\n%s", err, out)
	}
}
