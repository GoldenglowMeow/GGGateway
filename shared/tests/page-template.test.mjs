import { strict as assert } from "node:assert";
import { readFileSync } from "node:fs";
import test from "node:test";
import { runInNewContext } from "node:vm";

// Only exercise the template state transition. No browser, socket or page.
const source = readFileSync(new URL("../scripts/playground-hook.js", import.meta.url), "utf8");
const merger = source.slice(source.indexOf("function observeGenerate("), source.indexOf("function installFetchHooks("));
const visit = "x-aistudio-visit-id", context = "x-goog-ext-519733851-bin";
test("partial page templates never combine two visits", () => {
    for (const next of [{[visit]: "new"}, {[context]: "new"}, {}, {[visit]: "new", [context]: "new"}]) {
        const state = {templateHeaders: {}, observedGenerate: 0};
        const observe = runInNewContext(merger + "\nobserveGenerate", {
            state, W: {Headers}, statusSnapshot() {}, postNative() {},
        });
        observe({[visit]: "old", [context]: "old", "x-unrelated": "keep"});
        observe(next);
        assert.equal(state.templateHeaders[visit], next[visit]);
        assert.equal(state.templateHeaders[context], next[visit] ? next[context] : undefined);
        assert.equal(state.templateHeaders["x-unrelated"], "keep");
    }
});
