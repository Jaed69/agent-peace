// agent-peace: asks `agent-peace` before a subagent or a heavy command starts. Written by `agent-peace install`.
// Off unless switched on for the chat, its project or everything; while off it starts no process.
// It fails open: if agent-peace is missing, broken or slow, the call goes through.
import { spawn } from "node:child_process";
import { existsSync, lstatSync, readFileSync, realpathSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { homedir } from "node:os";
import { join } from "node:path";

// Milliseconds from the environment. 0 is a value: AGENT_PEACE_WAIT_MS=0 means no wait.
function setting(name: string, fallback: number): number {
	const value = Number(process.env[name] || fallback);
	return value >= 0 ? value : fallback;
}

// This process and those above it, named as agent-peace names a chat: id, start time and boot.
function ancestors(): string[] {
	const root = process.env.AGENT_PEACE_ROOT || "/";
	const read = (path: string) => readFileSync(join(root, path), "utf8");
	const keys: string[] = [];
	try {
		let boot = "";
		try {
			boot = read("proc/sys/kernel/random/boot_id").trim();
		} catch {}
		for (let pid = process.pid; pid > 0 && keys.length < 64; ) {
			const stat = read(`proc/${pid}/stat`);
			const fields = stat.slice(stat.lastIndexOf(")") + 2).split(" "); // state ppid ... starttime
			keys.push(`${pid}:${fields[19]}:${boot}`);
			pid = Number(fields[1]);
		}
	} catch {} // what was read is enough
	return keys;
}

function stateFolder(): string {
	return join(process.env.XDG_STATE_HOME || join(homedir(), ".local", "state"), "agent-peace");
}

// Why the program gave no answer; an aborted question is not its failure.
type Failure = "missing" | "error" | "slow" | "aborted";

// Only this side sees those failures: they are counted in a small file of numbers, which
// `agent-peace report` reads. Losing a count is fine; failing a call is not.
function note(failure: Failure) {
	if (failure === "aborted") return;
	try {
		const file = join(stateFolder(), "failures.json");
		let notes: any;
		try {
			const info = lstatSync(file);
			if (!info.isFile()) return; // reading a pipe would hang the session
			if (info.size <= 512) notes = JSON.parse(readFileSync(file, "utf8"));
		} catch {} // none yet, or damaged: start again
		if (notes?.version > 1) return; // a later version's: left as it is
		if (notes?.version !== 1) notes = { version: 1, since: new Date().toISOString().slice(0, 10) };
		notes[failure] = (Number(notes[failure]) || 0) + 1;
		const temp = `${file}.${process.pid}`;
		try {
			writeFileSync(temp, JSON.stringify(notes), { mode: 0o600 });
			renameSync(temp, file);
		} catch {
			rmSync(temp, { force: true });
		}
	} catch {}
}

function failureOf(error: unknown): Failure {
	const code = (error as { code?: string } | undefined)?.code;
	return code === "ENOENT" || code === "ENOTDIR" ? "missing" : "error";
}

// Whether agent-peace is on here: the chat, the folder or everything. It reads one small file (see
// switches.go); without it, or if it cannot be understood, it is off.
function isOn(chat: string[], folder?: string): boolean {
	try {
		const on = JSON.parse(readFileSync(join(stateFolder(), "on.json"), "utf8"));
		if (on.all === true) return true;
		if (on.chats?.some((key: string) => chat.includes(key))) return true;
		if (!on.projects?.length) return false;
		const real = realpathSync(folder || process.cwd());
		return on.projects.some((project: string) => real === project || real.startsWith(project.replace(/\/?$/, "/")));
	} catch {
		return false;
	}
}

// A cheap superset of what `agent-peace heavy` calls heavy, so ordinary commands start no process.
const MAY_BE_HEAVY =
	/py\.?test|\bdocker\b[\s\S]*\b(build|run|exec|up|bake)\b|\bcargo\b[\s\S]*\b(build|test|b|t|check|c|clippy|bench|install|nextest)\b|\bgo\b[\s\S]*\btest\b|\b(npm|pnpm|yarn|bun)\b[\s\S]*\b(build|test)\b|\bplaywright\b[\s\S]*\btest\b|\bmvnw?\b|\bgradlew?\b|\bvitest\b|\bjest\b|--test\b|\b(next|vite|nuxt|astro)\b[\s\S]*\bbuild\b|\bg?make\b|\bffmpeg\b|\bwhisperx?\b/;
// Only the start of a command is looked at, so that a huge one cannot stall the session.
const PREFILTER_CHARS = 16 * 1024;

// The user's own patterns are Go regular expressions: only their first literal word is checked here.
function mayMatchExtra(command: string): boolean {
	const config = join(process.env.XDG_CONFIG_HOME || join(homedir(), ".config"), "agent-peace", "config.json");
	let patterns: unknown;
	try {
		patterns = JSON.parse(readFileSync(config, "utf8")).extra_heavy_patterns;
	} catch {
		return false;
	}
	return Array.isArray(patterns) && patterns.some((pattern) => {
		const word = /^\^?([A-Za-z0-9_\/-]+)(.?)/.exec(String(pattern));
		if (!word || String(pattern).includes("|")) return true;
		return command.includes(/[?*{]/.test(word[2]) ? word[1].slice(0, -1) : word[1]);
	});
}

function commandText(input: unknown): string {
	const command = (input as { command?: unknown } | undefined)?.command;
	return Array.isArray(command) ? command.join(" ") : typeof command === "string" ? command : "";
}

function program(): string {
	const installed = join(homedir(), ".local", "bin", "agent-peace");
	return process.env.AGENT_PEACE_BIN || (existsSync(installed) ? installed : "agent-peace");
}

type Answer = {
	allowed?: boolean; running?: number; limit?: number; reason?: string; approval?: string;
	sibling?: boolean; fixed?: boolean; code?: string;
};

type Ran = { code: number | null; out: string; errors: string };

// Runs agent-peace and resolves to what it said, or to why it said nothing.
// folder is where the command would run: it learns what it takes in each project.
// With isAnswer, it resolves as soon as the output is one: the program may still be writing the
// count, on a disk that may be saturated, and that must not hold the call.
function run(
	args: string[], input: string, limit: number, signal?: AbortSignal, folder?: string, isAnswer?: (out: string) => boolean,
): Promise<Ran | Failure> {
	return new Promise((resolve) => {
		let child: ReturnType<typeof spawn>;
		try {
			const cwd = folder && existsSync(folder) ? folder : undefined; // a missing one would fail the spawn
			child = spawn(program(), args, { cwd, stdio: ["pipe", "pipe", "pipe"] });
		} catch (error) {
			resolve(failureOf(error)); // some failures (ENOEXEC, ENOTDIR) throw instead of emitting `error`
			return;
		}
		let out = "";
		let errors = "";
		let done = false;
		const tell = (ran: Ran | Failure) => {
			signal?.removeEventListener("abort", cancel);
			resolve(ran); // only the first one counts
		};
		const finish = (ran: Ran | Failure) => {
			if (done) return;
			done = true;
			clearTimeout(timer);
			child.kill("SIGKILL");
			child.stdin?.destroy();
			child.stdout?.destroy();
			child.stderr?.destroy();
			child.unref();
			tell(ran);
		};
		const cancel = () => finish("aborted");
		const timer = setTimeout(() => finish("slow"), limit);
		signal?.addEventListener("abort", cancel);
		child.on("error", (error) => finish(failureOf(error)));
		child.stdin?.on("error", () => {});
		child.stdout?.on("data", (chunk) => {
			out += chunk;
			if (!isAnswer?.(out)) return;
			timer.unref(); // it still ends a program that hangs
			tell({ code: null, out, errors });
		});
		child.stderr?.on("data", (chunk) => (errors += chunk));
		child.on("close", (code) => finish({ code, out, errors }));
		child.stdin?.end(input);
	});
}

function parsed(out: string): Answer | null {
	try {
		return JSON.parse(out);
	} catch {
		return null;
	}
}

// Resolves to null when there is no usable answer.
async function ask(args: string[], input: string, signal?: AbortSignal, folder?: string): Promise<Answer | null> {
	const ran = await run(args, input, setting("AGENT_PEACE_TIMEOUT_MS", 3000) || 3000, signal, folder,
		(out) => out.endsWith("\n") && parsed(out) !== null);
	const answer = typeof ran === "string" ? null : parsed(ran.out);
	// A release says nothing; a question has to be answered.
	if (args[0] !== "release" && typeof answer?.allowed !== "boolean") note(typeof ran === "string" ? ran : "error");
	return answer;
}

function pause(milliseconds: number, signal?: AbortSignal): Promise<void> {
	return new Promise((resolve) => {
		const done = () => {
			clearTimeout(timer);
			signal?.removeEventListener("abort", done);
			resolve();
		};
		const timer = setTimeout(done, milliseconds);
		signal?.addEventListener("abort", done);
		if (signal?.aborted) done();
	});
}

function refusal(kind: string, answer: Answer | null) {
	const { running = 0, limit = 0, reason = "", sibling = false, fixed = false } = answer ?? {};
	// By cost there is no number to reach; a configured one is worth naming.
	const cap = fixed ? `, fixed limit ${limit}` : "";
	const what = kind === "subagent"
		? `No room for another subagent now (${running} running, limit ${limit})`
		: `No turn for another heavy command now (${running} running or about to start${cap})`;
	const [why, todo] = sibling
		? [
			"another call of this same message holds the place and cannot start until all of them are checked, so waiting cannot help",
			"Launch them one after another: ask for this one when the previous one ends",
		]
		: [reason, "Continue with other work and retry when a running one ends"];
	return { block: true, reason: `agent-peace: ${what}: ${why}. ${todo}; never work around it.` };
}

export default function (pi: any) {
	// Approvals of calls that have not finished: sibling calls are all checked before any of them runs,
	// so theirs must be kept alive while a later one waits.
	const held = new Map<string, { approval: string; tool: string }>();
	let warned = false; // once per session: every call would repeat it
	let took: number | undefined; // by the last answer; told with the next question, for the report
	const chat = ancestors(); // read once: it does not change

	const gate = async (event: any, ctx: any) => {
		const tool = String(event.toolName).toLowerCase();
		const shell = tool === "bash" || tool === "bash_background" || tool === "monitor";
		if (!shell && tool !== "subagent_run" && tool !== "subagent_continue") return;
		if (!isOn(chat, ctx?.cwd)) return;

		let kind = "subagent";
		let input = "";
		if (shell) {
			kind = "heavy";
			input = commandText(event.input);
			const head = input.slice(0, PREFILTER_CHARS);
			if (!MAY_BE_HEAVY.test(head) && !mayMatchExtra(head)) return;
		}

		const signal: AbortSignal | undefined = ctx?.signal;
		// A place in the queue lasts 10 s without asking: never pause that long, even with a slow answer.
		const every = Math.min(setting("AGENT_PEACE_RETRY_MS", 5000) || 5000, 6000);
		const wait = setting("AGENT_PEACE_WAIT_MS", 20000);
		// A time, not a number of tries: slow answers do not stretch the wait.
		const deadline = Date.now() + wait;
		// The same place in the queue every time this call asks; one that will not wait takes none.
		const turn = `${process.pid}-${event.toolCallId}`;
		const queue = [...(wait > 0 ? ["--turn", turn] : []), "--chat", String(process.pid)];
		const began = Date.now();
		let waited = 0;
		// What the count is told: how long this call has waited and how long an answer took.
		const times = () => ["--waited", String(waited), ...(took === undefined ? [] : ["--took", String(took)])];
		const giveUp = async (answer: Answer | null) => {
			if (wait > 0 && !answer?.sibling) { // a sibling's is gone already, and counted
				// An aborted call was not refused.
				const refused = signal?.aborted || !answer?.code ? [] : ["--refused", `${kind}:${answer.code}`, ...times()];
				await ask(["release", turn, ...refused], "");
			}
			return refusal(kind, answer);
		};
		for (;;) {
			const keep = [...held.values()].flatMap(({ approval }) => ["--keep", approval]);
			const asked = Date.now();
			const answer = await ask([kind, "--json", ...keep, ...queue, ...times()], input, signal, ctx?.cwd);
			if (answer) took = Math.max(0, Date.now() - asked);
			// Recorded even if aborted meanwhile: the end of the call gives it back.
			if (answer?.approval) held.set(event.toolCallId, { approval: answer.approval, tool });
			if (signal?.aborted) return giveUp(answer);
			if (!answer && !warned && ctx?.hasUI) {
				warned = true;
				ctx.ui.notify("agent-peace is not answering: calls go through unchecked. Check with: agent-peace status", "warning");
			}
			if (answer?.allowed !== false) return;
			const left = deadline - Date.now();
			if (answer.sibling || left <= 0) return giveUp(answer);
			await pause(Math.min(every, left), signal);
			if (signal?.aborted) return giveUp(answer);
			waited = Math.max(1, Date.now() - began);
			if (!isOn(chat, ctx?.cwd)) { // turned off while waiting
				await ask(["release", turn], "");
				return;
			}
		}
	};

	// pi blocks a call whose handler throws, so a fault of this extension must not reach it.
	pi.on("tool_call", async (event: any, ctx: any) => {
		try {
			return await gate(event, ctx);
		} catch {
			return;
		}
	});
	pi.on("tool_execution_end", async (event: any) => {
		const call = held.get(event.toolCallId);
		if (!call) return;
		held.delete(event.toolCallId);
		// A finished command frees its turn at once. A background job or a subagent may still be running
		// or starting, so theirs stays until agent-peace sees the process (or it expires), unless the call
		// failed: blocked, aborted or refused, nothing started.
		if (call.tool === "bash" || event.isError) await ask(["release", call.approval], "");
	});
	pi.on("agent_end", () => held.clear());

	// /agent-peace does the same as the command, for the chat it is typed in.
	pi.registerCommand?.("agent-peace", {
		description: "agent-peace: status, on or off [--project|--all], learned, report, choose, checkup",
		handler: async (args: string, ctx: any) => {
			const words = String(args ?? "").trim().split(/\s+/).filter(Boolean);
			const verb = words[0] ?? "status";
			if (!["status", "on", "off", "learned", "report", "choose", "checkup", "help"].includes(verb)) {
				ctx.ui?.notify(`agent-peace: wrong usage: "${verb}". Use: /agent-peace [status|on|off|learned|report|choose|checkup|help]`, "error");
				return;
			}
			const who = ["status", "on", "off"].includes(verb) ? ["--chat", String(process.pid)] : [];
			// Turning everything on or off waits for systemd.
			const ran = await run([verb, ...words.slice(1), ...who], "", 150_000, undefined, ctx.cwd);
			const said = typeof ran === "string" ? undefined : ran;
			const text = said && (said.out + said.errors).trim();
			ctx.ui?.notify(text || "agent-peace is not answering", said?.code === 0 ? "info" : "error");
		},
	});
}
