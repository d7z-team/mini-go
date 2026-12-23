const vscode = require('vscode');
const path = require('node:path');
const { spawn } = require('node:child_process');
const { createHash } = require('node:crypto');
const { LanguageClient } = require('vscode-languageclient/node');

const clients = new Map();
const children = new Set();
const frames = new Map();
const languages = ['mini-go', 'mrpc'];
let output, tests, disposed;
let pending = Promise.resolve();

function relativePath(root, file) {
    const rel = path.relative(root, file);
    if (path.isAbsolute(rel) || rel === '..' || rel.startsWith('..' + path.sep)) return;
    return rel.split(path.sep).join('/') || '.';
}

function absoluteSources(sources, root) {
    return sources.map(source => ({ ...source, directory: path.resolve(root, source.directory) }));
}

function project(uri, folder = vscode.workspace.getWorkspaceFolder(uri)) {
    const config = vscode.workspace.getConfiguration('mini-go', uri);
    const command = config.get('path', '').trim() || 'mini-go';
    const base = folder?.uri.fsPath || path.dirname(uri.fsPath);
    let cwd = base;
    let module = config.get('module', 'app');
    const collections = [];
    if (folder) {
        for (const [prefix, id] of Object.entries(config.get('projectDirectories', {}))) {
            if (!prefix || path.isAbsolute(prefix)) continue;
            const parent = path.resolve(base, prefix);
            if (!relativePath(base, parent)) continue;
            collections.push(parent);
            const child = relativePath(parent, uri.fsPath);
            if (!child?.includes('/')) continue;
            const root = path.join(parent, child.split('/', 1)[0]);
            if (root.length > cwd.length) {
                cwd = root;
                module = id;
            }
        }
    }
    const directory = folder && cwd === base ? folder.uri : vscode.Uri.file(cwd);
    const sources = config.get('sources', []);
    const options = {
        module, tags: config.get('tags', []),
        sources: cwd === base ? sources : absoluteSources(sources, base),
    };
    const scriptDirectories = cwd === base
        ? config.get('scriptDirectories', []).map(dir => path.posix.normalize(dir).replace(/\/$/, '')) : [];
    const relative = relativePath(cwd, uri.fsPath);
    const standalone = !folder || (!relative.endsWith('_test.mgo') &&
        scriptDirectories.some(dir => dir === '.' || relative.startsWith(dir + '/')));
    const pkg = path.posix.dirname(relative);
    const packageRoot = pkg === '.' ? '.' : './' + pkg;
    const root = standalone ? relative : packageRoot;
    const key = (folder ? directory : uri).toString();
    const projectDirectories = collections.map(dir => relativePath(cwd, dir)).filter(Boolean);
    return { key, folder, directory, cwd, command, options, root, packageRoot, standalone, scriptDirectories, projectDirectories };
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

function clientRouting({ key, folder, cwd, projectDirectories }, scheme, excludeDirectories) {
    const nested = excludeDirectories.map(dir => path.join(cwd, dir));
    const collections = projectDirectories.map(dir => path.join(cwd, dir));
    const excluded = file => nested.some(dir => relativePath(dir, file) !== undefined) ||
        collections.some(dir => relativePath(dir, file)?.includes('/'));
    const owns = id => {
        if (!id) return true;
        const uri = vscode.Uri.parse(id);
        if (uri.scheme === scheme) return true;
        if (uri.scheme !== 'file') return false;
        if (!folder) return uri.toString() === key;
        return relativePath(cwd, uri.fsPath) !== undefined && !excluded(uri.fsPath);
    };
    const middleware = {
        async sendRequest(type, params, token, next) {
            const id = params?.textDocument?.uri;
            if (id?.startsWith('debug:')) {
                const frame = frames.get(id);
                if (frame?.key !== key) return null;
                const module = Buffer.from(frame.module).toString('base64url');
                const target = vscode.Uri.from({ scheme, authority: 'source', path: '/' + module + '/' + frame.path });
                const doc = await vscode.workspace.openTextDocument(target).catch(() => undefined);
                if (!doc || frames.get(id) !== frame || token?.isCancellationRequested) return null;
                if (createHash('sha256').update(doc.getText()).digest('hex') !== frame.hash) return null;
                params = { ...params, textDocument: { ...params.textDocument, uri: target.toString() } };
            } else if (!owns(id)) return null;
            return next(type, params, token);
        },
        async sendNotification(type, next, params) {
            const id = params?.textDocument?.uri;
            if (id?.startsWith(scheme + ':') && (type.method || type) === 'textDocument/didChange') return;
            if (params?.changes && (type.method || type) === 'workspace/didChangeWatchedFiles') {
                const changes = params.changes.filter(change => !excluded(vscode.Uri.parse(change.uri).fsPath));
                if (!changes.length) return;
                params = { ...params, changes };
            }
            if (owns(id)) await next(type, params);
        },
        handleDiagnostics(uri, diagnostics, next) {
            if (owns(uri.toString())) next(uri, diagnostics);
        },
    };
    return { owns, middleware };
}

async function start(uri) {
    if (disposed || !vscode.workspace.isTrusted || uri.scheme !== 'file') return;
    const p = project(uri);
    const { key, directory, folder, cwd, command, options, root, scriptDirectories, projectDirectories } = p;
    if (clients.has(key)) return clients.get(key);
    const suffix = createHash('sha256').update(key).digest('hex').slice(0, 16);
    const watchers = [];
    const scope = directory === folder?.uri ? folder : { uri: directory, name: path.basename(cwd), index: folder?.index || 0 };
    const excludeDirectories = [];
    for (const other of vscode.workspace.workspaceFolders || []) {
        const rel = relativePath(cwd, other.uri.fsPath);
        if (rel && rel !== '.') excludeDirectories.push(rel);
    }
    const glob = folder ? '**/*.{mgo,mrpc}' : root.replace(/[\[\]*?{}]/g, '[$&]');
    const pattern = { baseUri: directory.toString(), pattern: glob };
    const scheme = 'mini-go-' + suffix;
    const { owns, middleware } = clientRouting(p, scheme, excludeDirectories);
    try {
        watchers.push(vscode.workspace.createFileSystemWatcher(new vscode.RelativePattern(directory, '**/*')));
        for (const { directory: extra } of options.sources) {
            watchers.push(vscode.workspace.createFileSystemWatcher(
                new vscode.RelativePattern(vscode.Uri.file(path.resolve(cwd, extra)), '**/*')));
        }
        const client = new LanguageClient('miniGo-' + suffix, 'Mini-Go (' + scope.name + ')',
            { command, args: ['lsp'], options: { cwd } }, {
                workspaceFolder: scope,
                documentSelector: [
                    ...languages.map(language => ({ language, scheme: 'file', pattern })),
                    { language: 'mini-go', scheme },
                    { language: 'mini-go', scheme: 'debug' },
                ],
                initializationOptions: {
                    ...options, standalone: !folder, scriptDirectories, projectDirectories, excludeDirectories,
                    contentScheme: scheme, resync: true,
                },
                middleware,
                synchronize: { fileEvents: watchers },
                outputChannel: output,
            });
        const entry = { client, watchers, owns, testIds: new Set(), key, revision: 0, scheme, uri, folder };
        clients.set(key, entry);
        client.onNotification('mini-go/resync', async ({ uri }) => {
            const doc = vscode.workspace.textDocuments.find(d => d.uri.toString() === uri);
            if (doc && owns(uri)) {
                await client.sendNotification('textDocument/didChange', {
                    textDocument: { uri, version: doc.version }, contentChanges: [{ text: doc.getText() }],
                });
            }
        });
        await client.start();
        const changed = file => {
            if (file.fsPath.endsWith('_test.mgo') && owns(file.toString())) scheduleDiscovery(entry);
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
            for (const entry of clients.values()) {
                const live = entry.folder
                    ? vscode.workspace.workspaceFolders?.some(folder => folder.uri.toString() === entry.folder.uri.toString())
                    : vscode.workspace.textDocuments.some(doc => doc.uri.scheme === entry.scheme);
                if (live) roots.set(entry.key, entry.uri);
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
    if (!entry.folder) return;
    clearTimeout(entry.timer);
    const revision = ++entry.revision;
    const symbols = await entry.client.sendRequest('workspace/symbol', { query: 'test:Test' });
    if (disposed || clients.get(entry.key) !== entry || revision !== entry.revision) return;
    const ids = new Set();
    for (const symbol of symbols || []) {
        if (symbol.kind !== 12 || !symbol.name.startsWith('Test')) continue;
        const uri = vscode.Uri.parse(symbol.location.uri);
        if (!uri.fsPath.endsWith('_test.mgo') || !entry.owns(symbol.location.uri)) continue;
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
    for (const doc of vscode.workspace.textDocuments) {
        if (!doc.isDirty || doc.uri.scheme !== 'file' || doc.languageId !== (contract ? 'mrpc' : 'mini-go')) continue;
        const file = doc.uri.fsPath;
        const local = single ? file === single : relativePath(cwd, file) &&
            (!vscode.workspace.getWorkspaceFolder(doc.uri) || relativePath(project(doc.uri).cwd, cwd));
        if ((local || directories.some(dir => relativePath(dir, file))) && !(await doc.save())) {
            throw new Error('请先保存 ' + doc.fileName);
        }
    }
}

function argumentsFor(command, p, testName) {
    const { module, tags, sources } = p.options;
    const args = [command];
    if (!p.standalone || command === 'test') args.push('-module', module);
    for (const source of sources) args.push('-source', source.module + '=' + source.directory);
    for (const tag of tags) args.push('-tag', tag);
    if (command === 'test' && typeof testName === 'string' && testName) args.push('-run', '^' + testName + '$');
    args.push(command === 'test' ? p.packageRoot : p.root);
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
        return vscode.debug.startDebugging(p.folder, launchConfiguration(p));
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

function launchConfiguration({ cwd, root, options }) {
    return { name: 'Mini-Go', type: 'mini-go', request: 'launch', cwd, root, ...options };
}

const debuggerProvider = {
    async resolveDebugConfiguration(folder, config) {
        const active = vscode.window.activeTextEditor?.document.uri;
        const uri = active?.scheme === 'file' && (!folder || vscode.workspace.getWorkspaceFolder(active)?.uri.toString() === folder.uri.toString())
            ? active : folder && vscode.Uri.joinPath(folder.uri, 'main.mgo');
        if (!uri) return;
        const defaults = launchConfiguration(project(uri, folder));
        if (config.cwd && config.cwd !== defaults.cwd && !config.sources) {
            defaults.sources = absoluteSources(defaults.sources, defaults.cwd);
        }
        return { ...defaults, ...config, virtualDependencies: true };
    },
    async resolveDebugConfigurationWithSubstitutedVariables(folder, config) {
        if (config.root.endsWith('.mgo')) delete config.module;
        await saveSources(config.cwd, config.root, config.sources);
        return config;
    },
    createDebugAdapterTracker(session) {
        const { cwd, root } = session.configuration;
        const entry = vscode.Uri.file(root.endsWith('.mgo')
            ? path.resolve(cwd, root) : path.resolve(cwd, root, 'main.mgo'));
        const key = project(entry).key;
        if (!clients.has(key)) enqueue(() => start(entry));
        const release = () => {
            for (const [id, frame] of frames) {
                if (frame.session === session.id) frames.delete(id);
            }
        };
        return {
            onDidSendMessage(message) {
                if (message.event === 'continued' || message.event === 'terminated') release();
                if (message.command !== 'stackTrace') return;
                for (const { source } of message.body?.stackFrames || []) {
                    const hash = source?.checksums?.find(item => item.algorithm === 'SHA256')?.checksum;
                    if (!source?.sourceReference || !source.adapterData?.module || !hash) continue;
                    const id = vscode.debug.asDebugSourceUri(source, session).toString();
                    frames.set(id, { ...source.adapterData, session: session.id, key, hash });
                }
            },
            onWillStopSession: release,
        };
    },
    createDebugAdapterDescriptor(session) {
        const uri = session.workspaceFolder?.uri || vscode.Uri.file(session.configuration.cwd);
        const { command } = project(uri, session.workspaceFolder);
        return new vscode.DebugAdapterExecutable(command, ['dap'], { cwd: session.configuration.cwd });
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
                const projects = vscode.workspace.getConfiguration('mini-go', folder.uri).get('projectDirectories', {});
                const nested = Object.keys(projects).length > 0;
                if (!nested && clients.has(folder.uri.toString())) continue;
                const files = await vscode.workspace.findFiles(
                    new vscode.RelativePattern(folder, '**/*_test.mgo'), undefined, nested ? undefined : 1);
                for (const file of files) {
                    if (!clients.has(project(file).key)) await start(file).catch(report);
                }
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
            for (const entry of clients.values()) {
                if (entry.folder || (doc.uri.toString() !== entry.key && doc.uri.scheme !== entry.scheme)) continue;
                enqueue(() => {
                    const live = vscode.workspace.textDocuments.some(d =>
                        d !== doc && (d.uri.toString() === entry.key || d.uri.scheme === entry.scheme));
                    if (!live) return stop(entry.key);
                });
            }
        }),
        vscode.workspace.onDidSaveTextDocument(doc => {
            if (doc.uri.scheme !== 'file' || !doc.uri.fsPath.endsWith('_test.mgo')) return;
            const entry = clients.get(project(doc.uri).key);
            if (entry) scheduleDiscovery(entry);
        }),
        vscode.workspace.onDidChangeConfiguration(event => {
            if (event.affectsConfiguration('mini-go')) refresh(true);
        }),
        vscode.workspace.onDidChangeWorkspaceFolders(() => refresh(true)),
        vscode.workspace.onDidGrantWorkspaceTrust(() => refresh()),
        vscode.debug.registerDebugConfigurationProvider('mini-go', debuggerProvider),
        vscode.debug.registerDebugAdapterTrackerFactory('mini-go', debuggerProvider),
        vscode.debug.registerDebugAdapterDescriptorFactory('mini-go', debuggerProvider),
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
    frames.clear();
    for (const child of children) child.kill();
    await pending;
    await Promise.all([...clients.keys()].map(stop));
}

module.exports = { activate, deactivate };
