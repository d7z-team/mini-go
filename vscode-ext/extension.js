const vscode = require('vscode');
const path = require('node:path');
const { spawn } = require('node:child_process');
const { createHash } = require('node:crypto');
const { LanguageClient } = require('vscode-languageclient/node');

const clients = new Map();
const children = new Set();
const languages = ['mini-go', 'mrpc'];
let output, tests, disposed;
let pending = Promise.resolve();

function project(uri, folder = vscode.workspace.getWorkspaceFolder(uri)) {
    const directory = folder?.uri || vscode.Uri.file(path.dirname(uri.fsPath));
    const cwd = directory.fsPath;
    const config = vscode.workspace.getConfiguration('mini-go', uri);
    const command = config.get('path', '').trim() || 'mini-go';
    const options = {
        module: config.get('module', 'app'),
        sources: config.get('sources', []),
        tags: config.get('tags', []),
    };
    const relative = path.relative(cwd, path.dirname(uri.fsPath)).split(path.sep).join('/');
    const root = folder ? (relative ? './' + relative : '.') : path.basename(uri.fsPath);
    const key = (folder?.uri || uri).toString();
    return { key, folder, directory, cwd, command, options, root };
}

function report(error) {
    const hint = error.code === 'ENOENT' ? '请检查 PATH 或 mini-go.path。' : '';
    output.appendLine(error.message);
    vscode.window.showErrorMessage('Mini-Go ' + error.message + ' ' + hint);
}

async function stop(key) {
    const entry = clients.get(key);
    if (!entry) return;
    clients.delete(key);
    clearTimeout(entry.timer);
    for (const watcher of entry.watchers) watcher.dispose();
    for (const id of entry.testIds) tests.items.delete(id);
    try {
        await entry.client.dispose();
    } catch (error) {
        output.warn(error.message);
    }
}

async function start(uri) {
    if (disposed || !vscode.workspace.isTrusted || uri.scheme !== 'file') return;
    const { key, directory, folder, cwd, command, options } = project(uri);
    if (clients.has(key)) return clients.get(key);
    const suffix = createHash('sha256').update(key).digest('hex').slice(0, 16);
    const watchers = [];
    const scope = folder || { uri: directory, name: path.basename(cwd), index: 0 };
    const glob = folder ? '**/*.{mgo,mrpc}' : path.basename(uri.fsPath).replace(/[\[\]*?{}]/g, '[$&]');
    const pattern = new vscode.RelativePattern(directory, glob);
    try {
        watchers.push(vscode.workspace.createFileSystemWatcher(pattern));
        for (const { directory: extra } of options.sources) {
            watchers.push(vscode.workspace.createFileSystemWatcher(
                new vscode.RelativePattern(vscode.Uri.file(path.resolve(cwd, extra)), '**/*.mgo')));
        }
        const client = new LanguageClient('miniGo-' + suffix, 'Mini-Go (' + scope.name + ')',
            { command, args: ['lsp'], options: { cwd } }, {
                workspaceFolder: scope,
                documentSelector: languages.map(language => ({ language, scheme: 'file', pattern })),
                initializationOptions: { ...options, standalone: !folder, contentScheme: 'mini-go-' + suffix },
                synchronize: { fileEvents: watchers },
                outputChannel: output,
            });
        const entry = { client, watchers, testIds: new Set(), key, revision: 0 };
        clients.set(key, entry);
        await client.start();
        const changed = file => {
            if (file.fsPath.endsWith('.mgo')) scheduleDiscovery(entry);
        };
        for (const event of ['onDidCreate', 'onDidChange', 'onDidDelete']) watchers[0][event](changed);
        await discover(entry).catch(report);
        return entry;
    } catch (error) {
        if (clients.has(key)) await stop(key);
        else for (const watcher of watchers) watcher.dispose();
        throw error;
    }
}

function enqueue(operation) {
    pending = pending.then(operation).catch(report);
    return pending;
}

function refresh(restart = false) {
    return enqueue(async () => {
        if (disposed || !vscode.workspace.isTrusted) return;
        const roots = new Map();
        if (restart) {
            for (const { uri } of vscode.workspace.workspaceFolders || []) {
                if (clients.has(uri.toString())) roots.set(uri.toString(), uri);
            }
            await Promise.all([...clients.keys()].map(stop));
        }
        for (const doc of vscode.workspace.textDocuments) {
            if (languages.includes(doc.languageId) && doc.uri.scheme === 'file') {
                roots.set(project(doc.uri).key, doc.uri);
            }
        }
        await Promise.all([...roots.values()].map(uri => start(uri).catch(report)));
    });
}

async function discover(entry) {
    clearTimeout(entry.timer);
    const revision = ++entry.revision;
    const symbols = await entry.client.sendRequest('workspace/symbol', { query: 'Test' });
    if (disposed || clients.get(entry.key) !== entry || revision !== entry.revision) return;
    const ids = new Set();
    for (const symbol of symbols || []) {
        if (symbol.kind !== 12 || !symbol.name.startsWith('Test')) continue;
        const uri = vscode.Uri.parse(symbol.location.uri);
        if (!uri.fsPath.endsWith('_test.mgo')) continue;
        const id = uri.toString() + '#' + symbol.name;
        ids.add(id);
        const existing = tests.items.get(id);
        const item = existing || tests.createTestItem(id, symbol.name, uri);
        item.description = symbol.containerName;
        item.range = entry.client.protocol2CodeConverter.asRange(symbol.location.range);
        if (!existing) tests.items.add(item);
    }
    for (const id of entry.testIds) {
        if (!ids.has(id)) tests.items.delete(id);
    }
    entry.testIds = ids;
}

function scheduleDiscovery(entry) {
    clearTimeout(entry.timer);
    entry.timer = setTimeout(() => {
        if (clients.get(entry.key) === entry) discover(entry).catch(report);
    }, 350);
}

async function saveSources(cwd, root, sources = []) {
    if (!vscode.workspace.isTrusted) throw new Error('需要受信任的工作区。');
    const single = root.endsWith('.mgo') && path.resolve(cwd, root);
    const contract = root.endsWith('.mrpc');
    const directories = contract ? [] : sources.map(source => path.resolve(cwd, source.directory));
    if (!single) directories.push(cwd);
    for (const doc of vscode.workspace.textDocuments) {
        if (!doc.isDirty || doc.uri.scheme !== 'file' || doc.languageId !== (contract ? 'mrpc' : 'mini-go')) continue;
        const selected = doc.uri.fsPath === single || directories.some(dir => {
            const relative = path.relative(dir, doc.uri.fsPath);
            return !path.isAbsolute(relative) && relative !== '..' && !relative.startsWith('..' + path.sep);
        });
        if (selected && !(await doc.save())) {
            throw new Error('请先保存 ' + doc.fileName);
        }
    }
}

function argumentsFor(command, p, testName) {
    const { module, tags, sources } = p.options;
    const args = [command];
    if (p.folder || command === 'test') args.push('-module', module);
    for (const source of sources) args.push('-source', source.module + '=' + source.directory);
    for (const tag of tags) args.push('-tag', tag);
    if (command === 'test' && typeof testName === 'string' && testName) args.push('-run', '^' + testName + '$');
    args.push(!p.folder && command === 'test' ? '.' : p.root);
    return args;
}

async function execute(p, args, token, write = text => output.append(text)) {
    await saveSources(p.cwd, args.at(-1), p.options.sources);
    if (disposed || token?.isCancellationRequested) return;
    output.appendLine([p.command, ...args].join(' '));
    await new Promise((resolve, reject) => {
        const child = spawn(p.command, args, { cwd: p.cwd, stdio: ['ignore', 'pipe', 'pipe'] });
        children.add(child);
        const cancel = token?.onCancellationRequested(() => child.kill());
        for (const stream of [child.stdout, child.stderr]) stream.setEncoding('utf8').on('data', write);
        child.once('error', reject);
        child.once('close', code => {
            cancel?.dispose();
            children.delete(child);
            if (code === 0 || token?.isCancellationRequested) resolve();
            else reject(new Error(args[0] + ' 失败，请查看输出。'));
        });
    });
}

async function runTests(request, token) {
    const run = tests.createTestRun(request);
    const selected = request.include ? [...request.include] : [];
    if (!request.include) tests.items.forEach(item => selected.push(item));
    try {
        for (const item of selected) {
            if (token.isCancellationRequested) break;
            if (request.exclude?.includes(item)) continue;
            const p = project(item.uri);
            run.started(item);
            try {
                await execute(p, argumentsFor('test', p, item.label), token,
                    text => run.appendOutput(text.replace(/\r?\n/g, '\r\n'), undefined, item));
                if (token.isCancellationRequested) run.skipped(item);
                else run.passed(item);
            } catch (error) {
                run.failed(item, new vscode.TestMessage(error.message));
            }
        }
    } finally {
        run.end();
    }
}

async function command(name, uri = vscode.window.activeTextEditor?.document.uri, testName) {
    if (!uri || uri.scheme !== 'file') throw new Error('请打开本地源码。');
    const p = project(uri);
    if (name === 'debug') {
        return vscode.debug.startDebugging(p.folder, { type: 'mini-go', request: 'launch', name: 'Mini-Go', cwd: p.cwd, root: p.root });
    }
    if (name === 'run') {
        await saveSources(p.cwd, p.root, p.options.sources);
        const execution = new vscode.ProcessExecution(p.command, argumentsFor('run', p), { cwd: p.cwd });
        const task = new vscode.Task({ type: 'mini-go' }, p.folder || vscode.TaskScope.Global, 'Run', 'Mini-Go', execution);
        return vscode.tasks.executeTask(task);
    }
    output.show(true);
    if (name === 'generate') {
        const dest = await vscode.window.showSaveDialog({
            defaultUri: vscode.Uri.file(uri.fsPath.replace(/\.mrpc$/, '_mrpc_gen.mgo')),
            filters: { 'Mini-Go': ['mgo'] },
        });
        if (!dest) return;
        const args = ['rpc', 'generate', '-siblings', '-mgo-out', dest.fsPath];
        const pkg = await vscode.window.showInputBox({ prompt: 'Mini-Go 包名，留空使用契约中的 mgo_package' });
        if (pkg === undefined) return;
        if (pkg.trim()) args.push('-mgo-package', pkg.trim());
        args.push('--', path.relative(p.cwd, uri.fsPath));
        return execute(p, args);
    }
    return execute(p, argumentsFor(name, p, testName));
}

const debuggerConfig = {
    async resolveDebugConfiguration(folder, config) {
        const active = vscode.window.activeTextEditor?.document.uri;
        const uri = active?.scheme === 'file' && (!folder || vscode.workspace.getWorkspaceFolder(active)?.uri.toString() === folder.uri.toString())
            ? active : folder && vscode.Uri.joinPath(folder.uri, 'main.mgo');
        if (!uri) return;
        const p = project(uri, folder);
        return { name: 'Mini-Go', type: 'mini-go', request: 'launch', cwd: p.cwd, root: p.root, ...p.options, ...config };
    },
    async resolveDebugConfigurationWithSubstitutedVariables(folder, config) {
        if (config.root.endsWith('.mgo')) delete config.module;
        await saveSources(config.cwd, config.root, config.sources);
        return config;
    },
};

function activate(context) {
    disposed = false;
    output = vscode.window.createOutputChannel('Mini-Go', { log: true });
    tests = vscode.tests.createTestController('mini-go', 'Mini-Go');
    tests.resolveHandler = async item => {
        if (item || !vscode.workspace.isTrusted) return;
        await enqueue(async () => {
            const active = [...clients.values()];
            for (const folder of vscode.workspace.workspaceFolders || []) {
                if (clients.has(folder.uri.toString())) continue;
                const [file] = await vscode.workspace.findFiles(new vscode.RelativePattern(folder, '**/*_test.mgo'), undefined, 1);
                if (file) await start(file).catch(report);
            }
            await Promise.all(active.map(discover));
        });
    };
    tests.refreshHandler = () => tests.resolveHandler();
    context.subscriptions.push(output, tests,
        tests.createRunProfile('Mini-Go', vscode.TestRunProfileKind.Run, runTests, true),
        vscode.commands.registerCommand('mini-go.restartServer', () => refresh(true)),
        vscode.workspace.onDidOpenTextDocument(doc => {
            if (languages.includes(doc.languageId)) enqueue(() => start(doc.uri));
        }),
        vscode.workspace.onDidCloseTextDocument(doc => {
            if (doc.uri.scheme === 'file' && languages.includes(doc.languageId) && !vscode.workspace.getWorkspaceFolder(doc.uri)) {
                enqueue(() => stop(doc.uri.toString()));
            }
        }),
        vscode.workspace.onDidSaveTextDocument(doc => {
            if (doc.languageId !== 'mini-go') return;
            const entry = clients.get(project(doc.uri).key);
            if (entry) scheduleDiscovery(entry);
        }),
        vscode.workspace.onDidChangeConfiguration(event => {
            if (event.affectsConfiguration('mini-go')) refresh(true);
        }),
        vscode.workspace.onDidChangeWorkspaceFolders(() => refresh(true)),
        vscode.workspace.onDidGrantWorkspaceTrust(() => refresh()),
        vscode.debug.registerDebugConfigurationProvider('mini-go', debuggerConfig),
        vscode.debug.registerDebugAdapterDescriptorFactory('mini-go', {
            createDebugAdapterDescriptor(session) {
                const uri = session.workspaceFolder?.uri || vscode.Uri.file(session.configuration.cwd);
                const { command } = project(uri, session.workspaceFolder);
                return new vscode.DebugAdapterExecutable(command, ['dap'], { cwd: session.configuration.cwd });
            },
        }),
        vscode.languages.registerCodeLensProvider({ language: 'mini-go', scheme: 'file' }, {
            async provideCodeLenses(document, token) {
                const entry = await enqueue(() => start(document.uri));
                if (!entry || token.isCancellationRequested) return [];
                const symbols = await entry.client.sendRequest('textDocument/documentSymbol',
                    { textDocument: { uri: document.uri.toString() } }, token);
                const lenses = [];
                for (const symbol of symbols || []) {
                    if (symbol.kind !== 12) continue;
                    const range = entry.client.protocol2CodeConverter.asRange(symbol.selectionRange);
                    const add = (title, id, ...args) => lenses.push(new vscode.CodeLens(range, {
                        title, command: 'mini-go.' + id, arguments: [document.uri, ...args],
                    }));
                    if (symbol.name === 'main') {
                        add('运行', 'run');
                        add('调试', 'debug');
                    } else if (document.uri.fsPath.endsWith('_test.mgo') && symbol.name.startsWith('Test')) {
                        add('运行测试', 'test', symbol.name);
                    }
                }
                return lenses;
            },
        }),
    );
    for (const name of ['run', 'debug', 'test', 'check', 'generate']) {
        context.subscriptions.push(vscode.commands.registerCommand('mini-go.' + name,
            (uri, testName) => command(name, uri, testName).catch(report)));
    }
    return refresh();
}

async function deactivate() {
    disposed = true;
    for (const child of children) child.kill();
    await pending;
    await Promise.all([...clients.keys()].map(stop));
}

module.exports = { activate, deactivate };
