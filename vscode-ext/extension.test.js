const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const test = require('node:test');
const { fileURLToPath, pathToFileURL } = require('node:url');

test('each trusted folder owns one client and shares build options with debug and run', async () => {
    const commands = new Map(), clients = new Set(), errors = [], tasks = [];
    let watchers = 0, debug, factory, fail, tests;
    const uri = file => ({ scheme: 'file', fsPath: file, toString: () => pathToFileURL(file).href });
    const folders = ['one', 'two'].map(name => ({ name, uri: uri(path.resolve(name)) }));
    const documents = folders.map(f => ({ languageId: 'mini-go', uri: uri(path.join(f.uri.fsPath, 'cmd', 'main.mgo')) }));
    const settings = { module: 'example', sources: [{ module: 'dep', directory: '../lib' }], tags: ['dev'] };
    const register = () => ({ dispose() {} });
    const testItems = new Map();
    const vscode = {
        Uri: { file: uri, parse: url => uri(fileURLToPath(url)) },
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
        tasks: { executeTask: task => tasks.push(task) },
    };
    class LanguageClient {
        constructor(id, name, server, options) {
            Object.assign(this, { id, options, server });
            this.requests = 0;
            this.protocol2CodeConverter = { asRange: r => r };
        }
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
    const sandbox = { module: { exports: {} }, clearTimeout, setTimeout, require(name) {
        if (name === 'vscode') return vscode;
        if (name === 'vscode-languageclient/node') return { LanguageClient };
        return require(name);
    } };
    vm.runInNewContext(fs.readFileSync(require.resolve('./extension.js'), 'utf8'), sandbox);
    const extension = sandbox.module.exports;
    await extension.activate({ subscriptions: [] });
    assert.equal(clients.size, 0);
    vscode.workspace.isTrusted = true;
    const restart = commands.get('mini-go.restartServer');
    await Promise.all([restart(), restart()]);
    assert.equal(clients.size, 2);
    assert.equal(watchers, 4);
    assert.equal(testItems.size, 2);
    assert.equal(new Set([...clients].map(c => c.options.initializationOptions.contentScheme)).size, 2);
    const config = await debug.resolveDebugConfiguration(folders[0], {});
    assert.equal(config.root, './cmd');
    assert.equal(config.cwd, folders[0].uri.fsPath);
    assert.equal(config.sources, settings.sources);
    assert.equal(config.tags, settings.tags);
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
    await commands.get('mini-go.run')(documents[0].uri);
    const first = [...clients].find(c => c.options.workspaceFolder === folders[0]);
    assert.equal(first.server.command, adapter.file);
    assert.equal(first.server.command, tasks[0].execution.file);
    assert.deepEqual([...tasks[0].execution.args], ['run', '-module', 'example', '-source', 'dep=../lib', '-tag', 'dev', './cmd']);
    const extra = { name: 'tests', uri: uri(path.resolve('tests')) };
    folders.push(extra);
    const item = [...testItems.values()][0];
    await tests.resolveHandler();
    const added = [...clients].find(c => c.options.workspaceFolder === extra);
    assert.equal(added.requests, 1, 'opening the test explorer should discover the new root once');
    assert.equal(testItems.get(item.id), item, 'refresh should retain the existing test item');
    await restart();
    assert.equal(testItems.size, 3, 'a workspace with tests but no open editor should survive a restart');
    folders.pop();

    const loose = uri(path.resolve('scratch', 'example.mgo'));
    documents.push({ languageId: 'mini-go', uri: loose });
    await restart();
    const standalone = [...clients].find(c => c.options.initializationOptions.standalone);
    assert.equal(standalone.options.documentSelector[0].pattern.pattern, 'example.mgo');
    await commands.get('mini-go.run')(loose);
    assert.deepEqual([...tasks[1].execution.args], ['run', '-source', 'dep=../lib', '-tag', 'dev', 'example.mgo']);
    fail = true;
    await restart();
    assert.match(errors[0], /test startup failure/);
    assert.equal(watchers, 0);
    assert.equal(testItems.size, 0);
    await extension.deactivate();
    assert.equal(clients.size, 0);
});
