// Loads the extension with a fake pi object and runs the steps read from stdin.
import fs, { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { syncBuiltinESMExports } from "node:module";
import { join, resolve } from "node:path";
import { pathToFileURL } from "node:url";

// With this set, the pauses between retries pass at once: the clock only moves
// by their length, so what the extension sees is exact.
let waited = 0;
if (process.env.AGENT_PEACE_HARNESS_SKIP_PAUSES) {
	const real = globalThis.setTimeout;
	let now = Date.now();
	Date.now = () => now;
	globalThis.setTimeout = (callback, ms) => {
		if (ms <= 3000) return real(callback, ms); // the time given to one question
		waited += ms;
		now += ms;
		return real(callback, 1);
	};
}

// With this set, this process is in the fake /proc as a chat: a pi started at that time.
if (process.env.AGENT_PEACE_HARNESS_PI) {
	const dir = join(process.env.AGENT_PEACE_ROOT, "proc", String(process.pid));
	mkdirSync(dir, { recursive: true });
	const parent = process.env.AGENT_PEACE_HARNESS_PARENT || 1;
	writeFileSync(join(dir, "stat"), `${process.pid} (pi) S ${parent}${" 0".repeat(17)} ${process.env.AGENT_PEACE_HARNESS_PI} 0 0 0 0 0\n`);
}
// Switches agent-peace on for the chat made of this process and that start time.
if (process.env.AGENT_PEACE_HARNESS_CHAT) {
	const dir = join(process.env.HOME, ".local/state/agent-peace");
	mkdirSync(dir, { recursive: true });
	writeFileSync(join(dir, "on.json"), JSON.stringify({ chats: [`${process.pid}:${process.env.AGENT_PEACE_HARNESS_CHAT}:`] }));
}

// Every file the extension reads is counted.
let reads = 0;
const realRead = fs.readFileSync;
fs.readFileSync = (...args) => {
	reads++;
	return realRead(...args);
};
syncBuiltinESMExports();

const handlers = {};
const commands = {};
const extension = await import(pathToFileURL(resolve(process.argv[2])));
extension.default({
	on: (name, handler) => (handlers[name] ??= []).push(handler),
	registerCommand: (name, command) => (commands[name] = command),
});

async function emit(name, event, ctx) {
	let result = null;
	for (const handler of handlers[name] ?? []) result = (await handler(event, ctx)) ?? result;
	return result;
}

const steps = JSON.parse(readFileSync(0, "utf8"));
const results = [];
const notices = [];
const ui = { notify: (message) => notices.push(message) };
for (const step of steps) {
	if (step.command !== undefined) {
		await commands["agent-peace"].handler(step.command, { hasUI: true, ui, cwd: step.cwd });
		continue;
	}
	if (step.end) {
		await emit("tool_execution_end", { toolCallId: step.end, isError: step.isError ?? false }, {});
		continue;
	}
	const controller = new AbortController();
	const abort = step.abortAfterMs && setTimeout(() => controller.abort(), step.abortAfterMs);
	const started = Date.now();
	const before = reads;
	const result = await emit(
		"tool_call",
		{ toolName: step.tool, toolCallId: step.id ?? "call", input: step.input ?? {} },
		{ signal: controller.signal, hasUI: true, ui, cwd: step.cwd },
	);
	clearTimeout(abort);
	results.push({ result, ms: Date.now() - started, reads: reads - before });
}
const timers = process.getActiveResourcesInfo().filter((kind) => kind === "Timeout").length;
process.stdout.write(JSON.stringify({ results, timers, waited, notices }));
