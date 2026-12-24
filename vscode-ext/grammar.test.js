const assert = require('node:assert/strict');
const fs = require('node:fs');
const test = require('node:test');
const textmate = require('vscode-textmate');
const oniguruma = require('vscode-oniguruma');

test('generated grammar tokenizes language facts without matching strings and comments', async () => {
    const wasm = fs.readFileSync(require.resolve('vscode-oniguruma/release/onig.wasm'));
    await oniguruma.loadWASM(wasm.buffer.slice(wasm.byteOffset, wasm.byteOffset + wasm.byteLength));
    const registry = new textmate.Registry({
        onigLib: Promise.resolve({ createOnigScanner: sources => new oniguruma.OnigScanner(sources), createOnigString: text => new oniguruma.OnigString(text) }),
        loadGrammar: async scope => {
            const name = scope === 'source.mrpc' ? 'mrpc' : 'mini-go';
            return JSON.parse(fs.readFileSync(require.resolve('./syntaxes/' + name + '.tmLanguage.json'), 'utf8'));
        },
    });
    try {
        const grammar = await registry.loadGrammar('source.mgo');
        for (const [text, scope] of [
            ['chan', 'keyword.control.mgo'], ['select', 'keyword.control.mgo'],
            ['int64', 'storage.type.mgo'], ['complex', 'support.function.builtin.mgo'],
            ['comparable', 'storage.type.mgo'], ['error', 'storage.type.mgo'],
            ['nil', 'constant.language.mgo'], ['iota', 'constant.language.mgo'],
            ['0x1.fp2', 'constant.numeric.mgo'], ['"select"', 'string.quoted.double.mgo'],
            ["'界'", 'string.quoted.single.mgo'], ['// select', 'comment.line.double-slash.mgo'],
        ]) {
            const { tokens } = grammar.tokenizeLine(text, textmate.INITIAL);
            assert(tokens.some(token => token.scopes.includes(scope)), `${text}: ${JSON.stringify(tokens)}`);
            if (text.startsWith('"') || text.startsWith('//')) assert(tokens.every(token => !token.scopes.includes('keyword.control.mgo')));
        }
        for (const [line, keyword] of [
            ['asm func lookup()', true], ['asm op peek() int {', true], ['x := asm {', true],
            ['x := asm vec.offset -1', true], ['x := asm peek', true],
            ['asm.Has(lookup)', false], ['asm := 1', false], ['var asm int', false], ['func f(asm int)', false],
        ]) {
            const start = line.indexOf('asm');
            const { tokens } = grammar.tokenizeLine(line, textmate.INITIAL);
            const matched = tokens.find(token => token.startIndex <= start && token.endIndex > start);
            assert.equal(matched.scopes.includes('keyword.control.mgo'), keyword, line);
        }
        const method = 'func (b Box) Echo[T ~int](x T) T { return x }';
        const { tokens } = grammar.tokenizeLine(method, textmate.INITIAL);
        for (const [word, scope] of [['func', 'keyword.control.mgo'], ['int', 'storage.type.mgo'], ['return', 'keyword.control.mgo']]) {
            const start = method.indexOf(word);
            assert(tokens.some(token => token.startIndex <= start && token.endIndex >= start + word.length && token.scopes.includes(scope)), `${word}: ${JSON.stringify(tokens)}`);
        }
        const rpc = await registry.loadGrammar('source.mrpc');
        const schema = 'bytestring complex64 complex128 -42 "service" // message';
        const actual = rpc.tokenizeLine(schema, textmate.INITIAL).tokens
            .filter(token => token.scopes.length > 1)
            .map(token => [schema.slice(token.startIndex, token.endIndex), token.scopes.at(-1)]);
        assert.deepEqual(actual.slice(0, 4), [
            ['bytestring', 'storage.type.mrpc'], ['complex64', 'storage.type.mrpc'],
            ['complex128', 'storage.type.mrpc'], ['-42', 'constant.numeric.mrpc'],
        ]);
        assert.ok(actual.every(([, scope]) => scope !== 'keyword.control.mrpc'));
    } finally { registry.dispose(); }
});
