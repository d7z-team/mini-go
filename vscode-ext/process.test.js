const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { pathToFileURL } = require('node:url');
const { execFileSync, spawn } = require('node:child_process');
const { once } = require('node:events');
const test = require('node:test');
const { StreamMessageReader, StreamMessageWriter, createMessageConnection } = require('vscode-jsonrpc/node');

test('editor and debugger use the same source revision', { timeout: 120000 }, async t => {
    const temp = fs.mkdtempSync(path.join(os.tmpdir(), 'mini-go editor '));
    const cwd = path.join(temp, 'project');
    fs.mkdirSync(cwd);
    const cli = path.join(temp, process.platform === 'win32' ? 'mini-go.exe' : 'mini-go');
    const filename = path.join(cwd, 'main.mgo');
    const uri = pathToFileURL(filename).href;
    const source = 'package main\nfunc main(){\n values:=[]int{1,42}\n /*中😀*/ println(values[1])\n panic("oops")\n}\n';
    fs.writeFileSync(filename, source);
    // A previous build in the workspace is not an embedded resource.
    fs.mkdirSync(path.join(cwd, 'bin'));
    const binary = path.join(cwd, 'bin', 'app');
    fs.writeFileSync(binary, '');
    fs.truncateSync(binary, 32 << 20);
    const children = new Set();
    t.after(async () => {
        await Promise.all([...children].map(child => {
            const done = once(child, 'close');
            child.kill('SIGKILL');
            return done;
        }));
        fs.rmSync(temp, { recursive: true, force: true });
    });
    execFileSync('go', ['build', '-o', cli, './cmd/mini-go'], { cwd: path.join(__dirname, '..') });

    function start(mode) {
        const child = spawn(cli, [mode], { cwd, stdio: ['pipe', 'pipe', 'inherit'] });
        children.add(child);
        child.once('close', () => children.delete(child));
        return [new StreamMessageReader(child.stdout), new StreamMessageWriter(child.stdin), once(child, 'close')];
    }
    const comment = '//' + 'x'.repeat(4 << 20) + '\n';
    const big = path.join(cwd, 'big.mgo');
    fs.writeFileSync(big, 'package main\nvar Huge=1\n' + comment);
    execFileSync(cli, ['check', 'big.mgo'], { cwd });
    execFileSync(cli, ['fmt', '-w', 'big.mgo'], { cwd });
    assert.match(fs.readFileSync(big, 'utf8').slice(0, 40), /var Huge = 1/);
    fs.mkdirSync(path.join(cwd, 'suite', 'first'), { recursive: true });
    fs.writeFileSync(path.join(cwd, 'suite', 'local.mgo'), 'package suite\nfunc SuiteLocal(){}\n');
    fs.writeFileSync(path.join(cwd, 'suite', 'first', 'main.mgo'), 'package main\nfunc SuiteChild(){}\n');
    const [input, output, closed] = start('lsp');
    const lsp = createMessageConnection(input, output);
    lsp.listen();
    const rootUri = pathToFileURL(cwd).href;
    await lsp.sendRequest('initialize', { rootUri, capabilities: {}, initializationOptions: { module: 'app', projectDirectories: ['suite'] } });
    await lsp.sendNotification('initialized', {});
    const symbols = await lsp.sendRequest('workspace/symbol', { query: 'Suite' });
    assert.deepEqual(symbols.map(symbol => symbol.name), ['SuiteLocal']);
    await lsp.sendNotification('textDocument/didOpen', { textDocument: { uri, version: 1, languageId: 'mini-go', text: source } });
    // Queue dependent incremental edits before awaiting their diagnostics.
    for (let version = 2; version <= 24; version++) {
        const at = { line: 2, character: 1 };
        await lsp.sendNotification('textDocument/didChange', {
            textDocument: { uri, version },
            contentChanges: [{ range: { start: at, end: at }, text: 'x' }],
        });
    }
    const hover = await lsp.sendRequest('textDocument/hover', { textDocument: { uri }, position: { line: 2, character: 2 } });
    assert.ok(hover.contents.value.includes('x'.repeat(23) + 'values'));
    const end = { line: 6, character: 0 };
    const position = { line: 2, character: 2 };
    for (const [version, range, text] of [
        [25, { start: end, end }, comment],
        [26, { start: end, end: { line: 7, character: 0 } }, ''],
    ]) {
        await lsp.sendNotification('textDocument/didChange', {
            textDocument: { uri, version }, contentChanges: [{ range, text }],
        });
        const result = await lsp.sendRequest('textDocument/hover', { textDocument: { uri }, position });
        assert.ok(result.contents.value.includes('x'.repeat(23) + 'values'));
    }
    await lsp.sendNotification('textDocument/didClose', { textDocument: { uri } });
    const original = await lsp.sendRequest('textDocument/hover', { textDocument: { uri }, position: { line: 2, character: 2 } });
    assert.match(original.contents.value, /\bvalues\b/);
    await lsp.sendRequest('shutdown');
    await lsp.sendNotification('exit');
    assert.equal((await closed)[0], 0);
    lsp.dispose();

    const [scriptInput, scriptOutput, scriptClosed] = start('lsp');
    const scripts = createMessageConnection(scriptInput, scriptOutput);
    const issues = new Map();
    scripts.onNotification('textDocument/publishDiagnostics', message => issues.set(message.uri, message.diagnostics));
    scripts.listen();
    await scripts.sendRequest('initialize', { rootUri, capabilities: {}, initializationOptions: { standalone: true } });
    await scripts.sendNotification('initialized', {});
    for (const name of ['one.mgo', 'two.mgo']) {
        const document = { uri: pathToFileURL(path.join(cwd, name)).href, languageId: 'mini-go', version: 1, text: source };
        await scripts.sendNotification('textDocument/didOpen', { textDocument: document });
        await scripts.sendRequest('textDocument/documentSymbol', { textDocument: { uri: document.uri } });
        assert.deepEqual(issues.get(document.uri), []);
    }
    assert.equal(issues.size, 2);
    await scripts.sendRequest('shutdown');
    await scripts.sendNotification('exit');
    assert.equal((await scriptClosed)[0], 0);
    scripts.dispose();

    const [reader, writer, exited] = start('dap');
    const messages = [];
    let resolve;
    reader.listen(message => { messages.push(message); resolve?.(); });
    let seq = 0;
    async function next() {
        if (!messages.length) await Promise.race([
            new Promise(done => { resolve = done; }),
            exited.then(() => { throw new Error('DAP exited before responding'); }),
        ]);
        return messages.shift();
    }
    async function request(command, args = {}) {
        await writer.write({ seq: ++seq, type: 'request', command, arguments: args });
        const response = await next();
        assert.equal(response.request_seq, seq, JSON.stringify(response));
        assert.ok(response.success, response.message);
        return response.body;
    }
    await request('initialize', { adapterID: 'mini-go', linesStartAt1: true, columnsStartAt1: true });
    await request('launch', { cwd, module: 'app', stopOnEntry: true });
    assert.equal((await next()).event, 'initialized');
    await request('setExceptionBreakpoints', { filters: ['uncaught'] });
    const { breakpoints } = await request('setBreakpoints', {
        source: { path: filename },
        breakpoints: [{ line: 4, condition: 'values[0] == 1' }],
    });
    const column = ' /*中😀*/ '.length + 1;
    assert.equal(breakpoints[0].column, column);
    await request('configurationDone');
    const entry = await next();
    assert.equal(entry.body.reason, 'entry');
    await request('continue', { threadId: entry.body.threadId });
    assert.equal((await next()).event, 'continued');
    const stop = await next();
    assert.equal(stop.body.reason, 'breakpoint');
    const threadId = stop.body.threadId;
    const frame = (await request('stackTrace', { threadId })).stackFrames[0];
    assert.equal(frame.source.path, filename);
    const hash = require('node:crypto').createHash('sha256').update(source).digest('hex');
    assert.deepEqual(frame.source.checksums, [{ algorithm: 'SHA256', checksum: hash }]);
    assert.equal(frame.column, column);
    assert.equal((await request('evaluate', { frameId: frame.id, expression: 'values[1]' })).result, '42');
    fs.writeFileSync(filename, source.replace('42', '7'));
    const snapshot = (await request('stackTrace', { threadId })).stackFrames[0].source;
    const frozen = await request('source', snapshot);
    assert.equal(frozen.content, source);
    assert.equal(frozen.mimeType, 'text/x-mini-go');
    assert.equal(snapshot.path, 'main.mgo');
    assert.deepEqual(snapshot.checksums, frame.source.checksums);
    assert.equal(snapshot.adapterData, undefined);
    await request('setBreakpoints', { source: { path: filename }, breakpoints: [{ line: 5, logMessage: 'value={values[1]}' }] });
    await request('continue', { threadId });
    assert.equal((await next()).event, 'continued');
    const events = [];
    while (true) {
        const message = await next();
        if (message.event === 'stopped') {
            assert.equal(message.body.reason, 'exception');
            break;
        }
        assert.equal(message.event, 'output', JSON.stringify(message));
        events.push(message.body);
    }
    assert.equal(events[0].output, '42\n');
    assert.ok(events.some(e => e.category === 'console' && e.output === 'value=42\n'));
    assert.match(events.at(-1).output, /oops/);
    assert.equal((await request('exceptionInfo', { threadId })).exceptionId, 'panic');
    await request('continue', { threadId });
    assert.equal((await next()).body.exitCode, 1);
    assert.equal((await next()).event, 'terminated');
    await request('disconnect');
    assert.equal((await exited)[0], 0);
    reader.dispose();
    writer.dispose();
});
