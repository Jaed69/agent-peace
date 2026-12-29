// Loads the extension with a fake pi object and runs the steps read from stdin.
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

// With this set, the pauses between retries pass at once and are added up.
let waited = 0;
if (process.env.AFORO_HARNESS_SKIP_PAUSES) {
	const real = globalThis.setTimeout;
	globalThis.setTimeout = (callback, ms) => {
		const pause = ms > 3000; // longer than the time given to one question
		if (pause) waited += ms;
		return real(callback, pause ? 1 : ms);
	};
}

const handlers = {};
const extension = await import(pathToFileURL(resolve(process.argv[2])));
extension.default({ on: (name, handler) => (handlers[name] ??= []).push(handler) });

async function emit(name, event, ctx) {
	let result = null;
	for (const handler of handlers[name] ?? []) result = (await handler(event, ctx)) ?? result;
	return result;
}

const steps = JSON.parse(readFileSync(0, "utf8"));
const results = [];
for (const step of steps) {
	if (step.end) {
		await emit("tool_execution_end", { toolCallId: step.end, isError: step.isError ?? false }, {});
		continue;
	}
	const controller = new AbortController();
	const abort = step.abortAfterMs && setTimeout(() => controller.abort(), step.abortAfterMs);
	const started = Date.now();
	const result = await emit(
		"tool_call",
		{ toolName: step.tool, toolCallId: step.id ?? "call", input: step.input ?? {} },
		{ signal: controller.signal },
	);
	clearTimeout(abort);
	results.push({ result, ms: Date.now() - started });
}
const timers = process.getActiveResourcesInfo().filter((kind) => kind === "Timeout").length;
process.stdout.write(JSON.stringify({ results, timers, waited }));
