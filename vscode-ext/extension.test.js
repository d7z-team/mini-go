const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const test = require('node:test');
const { fileURLToPath, pathToFileURL } = require('node:url');

test('trusted workspace clients', async t => {
    const commands = new Map(), clients = new Set(), errors = [];
    let watchers = 0, debug, factory, fail, tests, tracker;
    const uri = file => ({ scheme: 'file', fsPath: file, toString: () => pathToFileURL(file).href });
    const folders = ['one', 'two'].map(name => ({ name, uri: uri(path.resolve(name)) }));
    const documents = folders.map(f => ({ languageId: 'mini-go', uri: uri(path.join(f.uri.fsPath, 'cmd', 'main.mgo')) }));
    const settings = { module: 'example', sources: [{ module: 'dep', directory: '../lib' }], tags: ['dev'] };
    const register = () => ({ dispose() {} });
    const testItems = new Map();
    const vscode = {
        Uri: {
            file: uri,
            parse: url => url.startsWith('file:') ? uri(fileURLToPath(url)) : { scheme: new URL(url).protocol.slice(0, -1) },
            from: ({ scheme, authority, path }) => ({ scheme, toString: () => scheme + '://' + authority + path }),
        },
        RelativePattern: class { constructor(base, pattern) { Object.assign(this, { base, pattern }); } },
        workspace: {
            isTrusted: false,
            textDocuments: documents,
            workspaceFolders: folders,
            findFiles: async ({ base }) => [uri(path.join(base.uri.fsPath, 'main_test.mgo'))],
            getWorkspaceFolder: u => folders.find(f => u.fsPath.startsWith(f.uri.fsPath + path.sep) || f.uri.fsPath === u.fsPath),
            getConfiguration(_, u) {
                const root = this.getWorkspaceFolder(u)?.uri.fsPath || path.dirname(u.fsPath);
                return { get: (name, fallback) => name === 'path' ? path.join(root, 'mini-go') : settings[name] ?? fallback };
            },
            createFileSystemWatcher() {
                watchers++;
                return { dispose() { watchers--; }, onDidCreate: register, onDidChange: register, onDidDelete: register };
            },
            onDidChangeConfiguration: register, onDidCloseTextDocument: register, onDidOpenTextDocument: register, onDidSaveTextDocument: register,
            onDidChangeWorkspaceFolders: register, onDidGrantWorkspaceTrust: register,
        },
        window: {
            activeTextEditor: { document: documents[0] },
            createOutputChannel: () => ({ appendLine() {}, warn() {} }),
            showErrorMessage: message => errors.push(message),
        },
        commands: { registerCommand(name, callback) { commands.set(name, callback); return register(); } },
        debug: {
            startDebugging: (folder, config) => debug.resolveDebugConfiguration(folder, config),
            asDebugSourceUri: (source, session) => 'debug:' + source.path + '?session=' + session.id + '&ref=' + source.sourceReference,
            registerDebugAdapterTrackerFactory(_, provider) { tracker = provider; return register(); },
            registerDebugConfigurationProvider(_, provider) { debug = provider; return register(); },
            registerDebugAdapterDescriptorFactory(_, provider) { factory = provider; return register(); },
        },
        DebugAdapterExecutable: class { constructor(file, args) { Object.assign(this, { file, args }); } },
        languages: { registerCodeLensProvider: register },
        tests: { createTestController: () => (tests = {
            createRunProfile: register, createTestItem: (id, label) => ({ id, label }),
            items: { get: id => testItems.get(id), add: item => testItems.set(item.id, item), delete: id => testItems.delete(id) },
        }) },
        TestRunProfileKind: { Run: 1 },
        ProcessExecution: class { constructor(file, args) { Object.assign(this, { file, args }); } },
        Task: class { constructor(type, folder, name, source, execution) { this.execution = execution; } },
        TaskScope: { Global: 1 },
        tasks: { executeTask: task => task.execution },
    };
    class LanguageClient {
        constructor(id, name, server, options) {
            Object.assign(this, { id, options, server });
            this.requests = 0;
            this.protocol2CodeConverter = { asRange: r => r };
        }
        onNotification(method, fn) { this[method] = fn; }
        async start() {
            if (fail) throw new Error('test startup failure');
            assert.ok(![...clients].some(c => c.id === this.id));
            clients.add(this);
        }
        async dispose() { clients.delete(this); }
        async sendRequest(method) {
            assert.equal(method, 'workspace/symbol');
            this.requests++;
            const file = path.join(this.options.workspaceFolder.uri.fsPath, 'main_test.mgo');
            return [{ name: 'TestExample', kind: 12, location: { uri: uri(file).toString() } }];
        }
    }
    const sandbox = { Buffer, module: { exports: {} }, clearTimeout, setTimeout, require(name) {
        if (name === 'vscode') return vscode;
        if (name === 'vscode-languageclient/node') return { LanguageClient };
        return require(name);
    } };
    vm.runInNewContext(fs.readFileSync(require.resolve('./extension.js'), 'utf8'), sandbox);
    const extension = sandbox.module.exports;
    await extension.activate({ subscriptions: [] });
    t.after(async () => {
        await extension.deactivate();
        assert.equal(clients.size, 0);
    });
    assert.equal(clients.size, 0);
    vscode.workspace.isTrusted = true;
    const restart = commands.get('mini-go.restartServer');
    await Promise.all([restart(), restart()]);
    assert.equal(clients.size, 2);
    assert.equal(watchers, 4);
    assert.equal(testItems.size, 2);
    assert.equal(new Set([...clients].map(c => c.options.initializationOptions.contentScheme)).size, 2);
    const clientFor = folder => [...clients].find(c => c.options.workspaceFolder === folder);
    const definition = (client, uri) => client.options.middleware.sendRequest(
        'textDocument/definition', { textDocument: { uri } }, null, (_, params) => params.textDocument.uri);

    await t.test('run and debug share build options and save the selected sources', async () => {
        const config = await debug.resolveDebugConfiguration(folders[0], {});
        assert.equal(config.root, './cmd');
        assert.equal(config.cwd, folders[0].uri.fsPath);
        assert.deepEqual([...config.sources], settings.sources);
        assert.equal(config.tags, settings.tags);
        const custom = { cwd: path.resolve('one', 'cmd'), root: '.' };
        const inherited = await debug.resolveDebugConfiguration(folders[0], custom);
        assert.equal(path.resolve(custom.cwd, inherited.sources[0].directory), path.resolve('lib'));
        const sources = [{ module: 'dep', directory: 'vendor' }];
        const overridden = await debug.resolveDebugConfiguration(folders[0], { ...custom, sources });
        assert.deepEqual(overridden.sources, sources);
        const saved = [];
        for (const file of ['one/cmd/main.mgo', 'one/other.mgo', 'lib/util.mgo', 'lib2/other.mgo']) {
            documents.push({ languageId: 'mini-go', uri: uri(path.resolve(file)), isDirty: true, save() { saved.push(file); return true; } });
        }
        const file = await debug.resolveDebugConfigurationWithSubstitutedVariables(folders[0], { ...config, root: 'cmd/main.mgo' });
        assert.equal(file.module, undefined);
        assert.deepEqual(saved, ['one/cmd/main.mgo', 'lib/util.mgo']);
        documents.splice(2);
        const adapter = factory.createDebugAdapterDescriptor({ workspaceFolder: folders[0], configuration: config });
        assert.deepEqual([...adapter.args], ['dap']);
        const run = await commands.get('mini-go.run')(documents[0].uri);
        const first = clientFor(folders[0]);
        assert.equal(first.server.command, adapter.file);
        assert.equal(first.server.command, run.file);
        assert.deepEqual([...run.args], ['run', '-module', 'example', '-source', 'dep=../lib', '-tag', 'dev', './cmd']);
    });

    await t.test('document synchronization and debug navigation belong to the owning client', async () => {
        const first = clientFor(folders[0]);
        const scheme = first.options.initializationOptions.contentScheme;
        assert.ok(first.options.documentSelector.some(selector => selector.scheme === scheme));
        const own = documents[0].uri.toString();
        const foreign = documents[1].uri.toString();
        assert.equal(await definition(first, own), own);
        assert.equal(await definition(first, foreign), null);
        const sync = [];
        first.sendNotification = (type, params) => sync.push({ type, params });
        documents[0].getText = () => 'package main';
        documents[0].version = 15;
        await first['mini-go/resync']({ uri: own });
        assert.equal(sync[0].params.textDocument.version, 15);
        assert.equal(sync[0].params.contentChanges[0].text, documents[0].getText());
        const configuration = await debug.resolveDebugConfiguration(folders[0], {});
        const session = { id: '1', configuration, workspaceFolder: folders[0] };
        const handler = tracker.createDebugAdapterTracker(session);
        let text = 'package dep';
        vscode.workspace.openTextDocument = async () => ({ getText: () => text });
        const source = {
            sourceReference: 4, path: 'file.mgo', adapterData: { module: 'dep', path: 'file.mgo' },
            checksums: [{ algorithm: 'SHA256', checksum: require('node:crypto').createHash('sha256').update(text).digest('hex') }],
        };
        handler.onDidSendMessage({ command: 'stackTrace', body: { stackFrames: [{ source }] } });
        const frame = vscode.debug.asDebugSourceUri(source, session);
        assert.equal(await definition(first, frame), scheme + '://source/ZGVw/file.mgo');
        text += '\n';
        assert.equal(await definition(first, frame), null);
        text = 'package dep';
        const pending = definition(first, frame);
        handler.onWillStopSession();
        assert.equal(await pending, null);
    });

    await t.test('the test explorer retains unopened projects across restarts', async () => {
        const extra = { name: 'tests', uri: uri(path.resolve('tests')) };
        folders.push(extra);
        const item = [...testItems.values()][0];
        await tests.resolveHandler();
        const added = clientFor(extra);
        assert.equal(added.requests, 1, 'opening the test explorer should discover the new root once');
        assert.equal(testItems.get(item.id), item, 'refresh should retain the existing test item');
        await restart();
        assert.equal(testItems.size, 3, 'a workspace with tests but no open editor should survive a restart');
        folders.pop();
    });

    await t.test('loose files and script directories use file entry points', async () => {
        const loose = uri(path.resolve('scratch', 'example.mgo'));
        documents.push({ languageId: 'mini-go', uri: loose });
        await restart();
        const standalone = [...clients].find(c => c.options.initializationOptions.standalone);
        assert.equal(standalone.options.documentSelector[0].pattern.pattern, 'example.mgo');
        const run = await commands.get('mini-go.run')(loose);
        assert.deepEqual([...run.args], ['run', '-source', 'dep=../lib', '-tag', 'dev', 'example.mgo']);
        assert.equal(standalone.options.documentSelector[0].pattern.baseUri, uri(path.resolve('scratch')).toString());
        settings.scriptDirectories = ['cmd'];
        await restart();
        const script = await debug.resolveDebugConfiguration(folders[0], {});
        assert.equal(script.root, 'cmd/main.mgo');
        assert.equal([...clients].filter(c => c.options.initializationOptions.standalone).length, 1);
        assert.equal(testItems.size, 2);
        vscode.window.activeTextEditor = { document: { uri: uri(path.resolve('one', 'lib', 'foo.mgo')) } };
        assert.equal((await debug.resolveDebugConfiguration(folders[0], {})).root, './lib');
        const entry = await commands.get('mini-go.run')(documents[0].uri);
        assert.deepEqual([...entry.args], ['run', '-source', 'dep=../lib', '-tag', 'dev', 'cmd/main.mgo']);
        documents.pop();
        delete settings.scriptDirectories;
        vscode.window.activeTextEditor = { document: documents[0] };
    });

    await t.test('nested projects route edits, file events, launches and test discovery independently', async () => {
        settings.projectDirectories = { suite: 'nested' };
        const nested = uri(path.resolve('one', 'suite', 'example', 'lib', 'main.mgo'));
        const local = uri(path.resolve('one', 'suite', 'local.mgo'));
        const dirty = [];
        for (const file of [nested, local]) {
            documents.push({ languageId: 'mini-go', uri: file, isDirty: true, save() { dirty.push(file.fsPath); return true; } });
        }
        await restart();
        const parent = clientFor(folders[0]);
        const child = [...clients].find(c => c.options.initializationOptions.module === 'nested');
        assert.equal(child.server.options.cwd, path.resolve('one', 'suite', 'example'));
        assert.deepEqual([...parent.options.initializationOptions.projectDirectories], ['suite']);
        const launch = await commands.get('mini-go.debug')(nested);
        assert.equal(launch.module, 'nested');
        assert.equal(launch.cwd, child.server.options.cwd);
        assert.equal(launch.sources[0].directory, path.resolve('lib'));
        await commands.get('mini-go.run')();
        assert.deepEqual(dirty, [local.fsPath]);
        await debug.resolveDebugConfigurationWithSubstitutedVariables(folders[0], launch);
        assert.deepEqual(dirty, [local.fsPath, nested.fsPath]);
        const params = { textDocument: { uri: nested.toString() } };
        assert.equal(await definition(parent, nested.toString()), null);
        assert.equal(await definition(child, nested.toString()), nested.toString());
        const sent = [];
        for (const c of [parent, child]) {
            await c.options.middleware.sendNotification('textDocument/didOpen', () => sent.push(c.id), params);
        }
        assert.deepEqual(sent, [child.id]);
        const changes = [nested, local, uri(path.resolve('lib', 'lib.mgo'))].map(file => ({ uri: file.toString() }));
        let forwarded;
        await parent.options.middleware.sendNotification('workspace/didChangeWatchedFiles', (_, params) => { forwarded = params.changes; }, { changes });
        assert.deepEqual(forwarded, changes.slice(1));
        vscode.workspace.findFiles = async ({ base }) => base === folders[0]
            ? [uri(path.resolve('one', 'suite', 'sibling', 'main_test.mgo'))] : [];
        await tests.resolveHandler();
        assert.ok([...clients].some(c => c.server.options.cwd === path.resolve('one', 'suite', 'sibling')));
        settings.projectDirectories = { '.': 'root-child' };
        const direct = await commands.get('mini-go.debug')(documents[0].uri);
        assert.equal(direct.cwd, path.resolve('one', 'cmd'));
        assert.equal(direct.module, 'root-child');
        delete settings.projectDirectories;
        documents.splice(2);
    });

    await t.test('failed startup releases watchers and test items', async () => {
        fail = true;
        await restart();
        assert.match(errors[0], /test startup failure/);
        assert.equal(watchers, 0);
        assert.equal(testItems.size, 0);
    });
});
