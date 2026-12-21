const vscode = require('vscode');
const { LanguageClient } = require('vscode-languageclient/node');

let client;
let watcher;
let pending = Promise.resolve();
let disposed = false;

async function stop() {
    const previous = client;
    client = undefined;
    try {
        if (previous) await previous.dispose();
    } finally {
        if (watcher) watcher.dispose();
        watcher = undefined;
    }
}

async function start() {
    watcher = vscode.workspace.createFileSystemWatcher('**/*.{mgo,mrpc}');
    try {
        const config = vscode.workspace.getConfiguration('mini-go');
        const path = config.get('lsp.path', '');
        client = new LanguageClient(
            'miniGoLSP',
            'Mini-Go Language Server',
            { command: path.trim() ? path : 'mini-go', args: ['lsp'] },
            {
                documentSelector: [{ scheme: 'file', language: 'mini-go' }],
                initializationOptions: {
                    module: config.get('module', 'app'),
                    sources: config.get('sources', []),
                },
                synchronize: { fileEvents: watcher },
            },
        );
        await client.start();
    } catch (error) {
        await stop();
        throw error;
    }
}

function reportStartupError(error) {
    const hint = error.code === 'ENOENT' ? '请检查 PATH 或 mini-go.lsp.path 设置。' : '';
    vscode.window.showErrorMessage(`Mini-Go 语言服务器启动失败。${hint}\n${error.message}`);
}

function restart() {
    pending = pending.catch(() => {}).then(async () => {
        await stop();
        if (!disposed) await start();
    });
    return pending;
}

function activate(context) {
    disposed = false;
    context.subscriptions.push(
        vscode.commands.registerCommand('mini-go.restartServer', () =>
            restart().catch(reportStartupError),
        ),
        vscode.workspace.onDidChangeConfiguration((event) => {
            if (event.affectsConfiguration('mini-go')) {
                restart().catch(reportStartupError);
            }
        }),
    );
    restart().catch(reportStartupError);
}

function deactivate() {
    disposed = true;
    pending = pending.catch(() => {}).then(stop);
    return pending;
}

module.exports = { activate, deactivate };
