// aforo: asks `aforo` before a subagent or a heavy command starts. Written by `aforo instalar`.
// Off unless switched on for the chat, its project or everything; while off it starts no process.
// It fails open: if aforo is missing, broken or slow, the call goes through.
import { spawn } from "node:child_process";
import { existsSync, readFileSync, realpathSync } from "node:fs";
import { homedir } from "node:os";
import { join } from "node:path";

// Milliseconds from the environment. 0 is a value: AFORO_WAIT_MS=0 means no wait.
function setting(name: string, fallback: number): number {
	const value = Number(process.env[name] || fallback);
	return value >= 0 ? value : fallback;
}

// This process and those above it, named as aforo names a chat: id, start time and boot.
function ancestors(): string[] {
	const root = process.env.AFORO_ROOT || "/";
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

// Whether aforo is on here: the chat, the folder or everything. It reads one small file (see
// switches.go); without it, or if it cannot be understood, aforo is off.
function isOn(chat: string[], folder?: string): boolean {
	try {
		const state = process.env.XDG_STATE_HOME || join(homedir(), ".local", "state");
		const on = JSON.parse(readFileSync(join(state, "aforo", "on.json"), "utf8"));
		if (on.todos === true) return true;
		if (on.chats?.some((key: string) => chat.includes(key))) return true;
		if (!on.projects?.length) return false;
		const real = realpathSync(folder || process.cwd());
		return on.projects.some((project: string) => real === project || real.startsWith(project.replace(/\/?$/, "/")));
	} catch {
		return false;
	}
}

// A cheap superset of what `aforo pesado` calls heavy, so ordinary commands start no process.
const MAY_BE_HEAVY =
	/py\.?test|\bdocker\b[\s\S]*\b(build|run|exec|up|bake)\b|\bcargo\b[\s\S]*\b(build|test|b|t)\b|\bgo\b[\s\S]*\btest\b|\b(npm|pnpm|yarn|bun)\b[\s\S]*\b(build|test)\b|\bplaywright\b[\s\S]*\btest\b|\bmvnw?\b|\bgradlew?\b/;
// Only the start of a command is looked at, so that a huge one cannot stall the session.
const PREFILTER_CHARS = 16 * 1024;

// The user's own patterns are Go regular expressions: only their first literal word is checked here.
function mayMatchExtra(command: string): boolean {
	const config = join(process.env.XDG_CONFIG_HOME || join(homedir(), ".config"), "aforo", "config.json");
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
	const installed = join(homedir(), ".local", "bin", "aforo");
	return process.env.AFORO_BIN || (existsSync(installed) ? installed : "aforo");
}

type Answer = {
	allowed?: boolean; running?: number; limit?: number; reason?: string; approval?: string;
	sibling?: boolean; fixed?: boolean;
};

type Ran = { code: number | null; out: string; errors: string };

// Runs aforo and resolves to what it said, or to null if it could not or took too long.
// folder is where the command would run: aforo learns what it takes in each project.
function run(args: string[], input: string, limit: number, signal?: AbortSignal, folder?: string): Promise<Ran | null> {
	return new Promise((resolve) => {
		let child: ReturnType<typeof spawn>;
		try {
			const cwd = folder && existsSync(folder) ? folder : undefined; // a missing one would fail the spawn
			child = spawn(program(), args, { cwd, stdio: ["pipe", "pipe", "pipe"] });
		} catch {
			resolve(null); // some failures (ENOEXEC, ENOTDIR) throw instead of emitting `error`
			return;
		}
		let out = "";
		let errors = "";
		let done = false;
		const finish = (ran: Ran | null) => {
			if (done) return;
			done = true;
			clearTimeout(timer);
			signal?.removeEventListener("abort", cancel);
			child.kill("SIGKILL");
			child.stdin?.destroy();
			child.stdout?.destroy();
			child.stderr?.destroy();
			child.unref();
			resolve(ran);
		};
		const cancel = () => finish(null);
		const timer = setTimeout(cancel, limit);
		signal?.addEventListener("abort", cancel);
		child.on("error", cancel);
		child.stdin?.on("error", () => {});
		child.stdout?.on("data", (chunk) => (out += chunk));
		child.stderr?.on("data", (chunk) => (errors += chunk));
		child.on("close", (code) => finish({ code, out, errors }));
		child.stdin?.end(input);
	});
}

// Resolves to null when there is no usable answer.
async function ask(args: string[], input: string, signal?: AbortSignal, folder?: string): Promise<Answer | null> {
	const ran = await run(args, input, setting("AFORO_TIMEOUT_MS", 3000) || 3000, signal, folder);
	try {
		return ran && JSON.parse(ran.out);
	} catch {
		return null;
	}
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
	const [tope, cap] = fixed ? [`; límite fijo: ${limit}`, `, fixed limit ${limit}`] : ["", ""];
	const [es, en] = kind === "agente"
		? [`no entra otro subagente ahora. Corren ${running} y el límite es ${limit}`, `No room for another subagent: ${running} running, limit ${limit}`]
		: [`no hay turno para otro comando pesado ahora (en marcha o por empezar: ${running}${tope})`, `No turn for another heavy command now (running or about to start: ${running}${cap})`];
	const [why, todo, what] = sibling
		? [
			"el cupo lo tiene apartado otra llamada de este mismo mensaje, que no empieza hasta que se revisen todas, así que esperar no sirve",
			"Lánzalos uno tras otro: pide este cuando termine el anterior",
			"Another call of this same message holds the place, so waiting cannot help: launch them one after another",
		]
		: [reason, "Sigue con otro trabajo y reintenta cuando termine uno", "Continue with other work and retry when a running one ends"];
	return {
		block: true,
		reason: `aforo: ${es}: ${why}. ${todo}; no lo esquives. (${en}. ${what}; never work around it.)`,
	};
}

export default function (pi: any) {
	// Approvals of calls that have not finished: sibling calls are all checked before any of them runs,
	// so theirs must be kept alive while a later one waits.
	const held = new Map<string, { approval: string; tool: string }>();
	let warned = false; // once per session: every call would repeat it
	const chat = ancestors(); // read once: it does not change

	const gate = async (event: any, ctx: any) => {
		const tool = String(event.toolName).toLowerCase();
		const shell = tool === "bash" || tool === "bash_background";
		if (!shell && tool !== "subagent_run" && tool !== "subagent_continue") return;
		if (!isOn(chat, ctx?.cwd)) return;

		let kind = "agente";
		let input = "";
		if (shell) {
			kind = "pesado";
			input = commandText(event.input);
			const head = input.slice(0, PREFILTER_CHARS);
			if (!MAY_BE_HEAVY.test(head) && !mayMatchExtra(head)) return;
		}

		const signal: AbortSignal | undefined = ctx?.signal;
		// A place in the queue lasts 10 s without asking: never pause that long, even with a slow answer.
		const every = Math.min(setting("AFORO_RETRY_MS", 5000) || 5000, 6000);
		const wait = setting("AFORO_WAIT_MS", 20000);
		// A time, not a number of tries: slow answers do not stretch the wait.
		const deadline = Date.now() + wait;
		// The same place in the queue every time this call asks; one that will not wait takes none.
		const turn = `${process.pid}-${event.toolCallId}`;
		const queue = [...(wait > 0 ? ["--turno", turn] : []), "--chat", String(process.pid)];
		const giveUp = async (answer: Answer | null) => {
			if (wait > 0 && !answer?.sibling) await ask(["liberar", turn], ""); // a sibling's is gone already
			return refusal(kind, answer);
		};
		for (;;) {
			const keep = [...held.values()].flatMap(({ approval }) => ["--mantener", approval]);
			const answer = await ask([kind, "--json", ...keep, ...queue], input, signal, ctx?.cwd);
			// Recorded even if aborted meanwhile: the end of the call gives it back.
			if (answer?.approval) held.set(event.toolCallId, { approval: answer.approval, tool });
			if (signal?.aborted) return giveUp(answer);
			if (!answer && !warned && ctx?.hasUI) {
				warned = true;
				ctx.ui.notify("aforo no responde: las llamadas pasan sin control. Revisa con: aforo estado", "warning");
			}
			if (answer?.allowed !== false) return;
			const left = deadline - Date.now();
			if (answer.sibling || left <= 0) return giveUp(answer);
			await pause(Math.min(every, left), signal);
			if (signal?.aborted) return giveUp(answer);
			if (!isOn(chat, ctx?.cwd)) { // turned off while waiting
				await ask(["liberar", turn], "");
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
		// or starting, so theirs stays until aforo sees the process (or it expires), unless the call
		// failed: blocked, aborted or refused, nothing started.
		if (call.tool === "bash" || event.isError) await ask(["liberar", call.approval], "");
	});
	pi.on("agent_end", () => held.clear());

	// /aforo does the same as the command, for the chat it is typed in.
	pi.registerCommand?.("aforo", {
		description: "aforo: estado, activar o apagar [--proyecto|--todos], aprendido",
		handler: async (args: string, ctx: any) => {
			const words = String(args ?? "").trim().split(/\s+/).filter(Boolean);
			const verb = words[0] ?? "estado";
			if (!["estado", "activar", "apagar", "aprendido", "ayuda"].includes(verb)) {
				ctx.ui?.notify(`aforo: no entiendo "${verb}". Usa: /aforo [estado|activar|apagar|aprendido|ayuda]`, "error");
				return;
			}
			const who = ["estado", "activar", "apagar"].includes(verb) ? ["--chat", String(process.pid)] : [];
			// Turning everything on or off waits for systemd.
			const ran = await run([verb, ...words.slice(1), ...who], "", 150_000, undefined, ctx.cwd);
			const text = ran && (ran.out + ran.errors).trim();
			ctx.ui?.notify(text || "aforo no responde", ran?.code === 0 ? "info" : "error");
		},
	});
}
