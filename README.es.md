# agent-peace

**Evita que muchos agentes de programación te congelen la laptop, y les ayuda a elegir herramientas ligeras con datos y no por costumbre.**

[English](README.md)

| | Qué hace | Funciona con |
|---|---|---|
| **Elegir** | Mide y compara herramientas en tu computadora: Docker o no, Node o Bun, Go o Python, lo que puedas ejecutar | Cualquier agente, o tú |
| **Revisar** | Encuentra lo que se desperdicia: servidores MCP repetidos, procesos que no descansan, contenedores sin límites | Cualquier agente, o tú |
| **Turnos** | Decide cuándo puede empezar otro subagente u otro comando pesado | pi y Gentle Shell |

Solo Linux. Sin root, sin usar la red por su cuenta, sin telemetría. La herramienta responde en inglés.

## Instalar

```sh
curl -fsSL https://raw.githubusercontent.com/Jaed69/agent-peace/main/install.sh | sh
```

Descarga un solo archivo, comprueba que llegó bien y lo pone en `~/.local/bin`. También deja una guía para tus agentes:
los que abras desde entonces saben cuándo usarla. Nada más cambia hasta que lo pidas. La misma línea sirve para
actualizar.

<details>
<summary>Otras formas, y ver antes qué haría</summary>

```sh
# solo mostrar los cambios
curl -fsSL https://raw.githubusercontent.com/Jaed69/agent-peace/main/install.sh | sh -s -- --dry-run

# con Go 1.23 o más nuevo
go install github.com/Jaed69/agent-peace@latest && "$(go env GOPATH)/bin/agent-peace" install

# solo la guía para agentes, si ya tienes el programa
npx skills add Jaed69/agent-peace
```

Lee [qué escribe y qué podría salir mal](docs/trust.md) y [qué está comprobado](docs/status.md) (en inglés). Es un
proyecto personal, compartido tal como está, sin soporte garantizado.

</details>

## Primeros pasos

Pídeselo a tu agente con tus palabras:

> Usa agent-peace para decidir si esto debe ir en Docker.
>
> ¿Qué está gastando memoria en esta computadora? Revísalo con agent-peace.

O escríbelo tú:

```sh
agent-peace checkup --all                       # qué desperdicia ahora esta computadora
agent-peace compare "node job.js" "bun job.js"  # cuál cuesta menos aquí
agent-peace choose "resize images"              # antes de programar o instalar (en inglés encuentra más)
```

## Para tus agentes

`install` deja [una guía](skills/agent-peace/SKILL.md) donde los agentes las buscan:

| Agente | Dónde |
|---|---|
| Codex, pi, Gentle Shell, OpenCode, Gemini CLI | `~/.agents/skills/agent-peace/` |
| Claude Code | un enlace en `~/.claude/skills/` |

Les dice que comparen antes de construir, que expliquen la elección con sus números y que enciendan los turnos solo
cuando tú lo digas. Cualquier otro agente también puede usarla: dile que ejecute `agent-peace help`.

## Elegir herramientas ligeras

Estos comandos corren solo cuando alguien los llama, estén los turnos encendidos o apagados, y sirven con cualquier
agente o sin ninguno.

| Comando | Para qué |
|---|---|
| `agent-peace choose "achicar imágenes"` | Antes de programar o instalar: qué tiene esta máquina, qué existe ya aquí, qué se midió, qué se decidió antes y las preguntas que responder primero |
| `agent-peace measure -- npm run build` | Tiempo, CPU, memoria y disco de un comando, comparado con la última vez |
| `agent-peace compare "node job.js" "bun job.js"` | La misma tarea con varias herramientas: 5 corridas de cada una, por turnos |
| `agent-peace checkup` | Qué desperdicia este chat: servidores MCP repetidos, procesos que no descansan. `--all` mira toda la máquina y sus contenedores; `--time`, en qué se fue el tiempo de los agentes |

`compare` sirve para todo lo que puedas escribir: un lenguaje, un empaquetador, un contenedor contra el mismo
programa sin él. Para un servidor o algo que se queda abierto, agrega `--seconds 20` y verás lo que gasta en
reposo. `measure` y `compare` ejecutan de verdad tus comandos, y `compare` varias veces: no les des uno que
publique o borre.

[Cómo elegir](docs/choosing.md) (en inglés) tiene el método y lo medido en una laptop: lenguajes, Node o Bun,
Vite o Bun, con Docker o sin él.

## Evitar que la laptop se congele

Si pides trabajo a varios agentes a la vez, cada uno lanza subagentes, pruebas y compilaciones. Ninguno sabe qué están
haciendo los demás, así que la memoria se acaba y el escritorio deja de responder. Con los turnos encendidos,
agent-peace mira la máquina justo antes de cada lanzamiento y lo deja pasar o lo hace esperar.

Esta parte necesita [pi](https://github.com/earendil-works/pi) o
[Gentle Shell](https://github.com/Gentleman-Programming/gentle-shell), systemd y cgroup v2, y está **apagada hasta que
la enciendas**.

```console
$ agent-peace status
agent-peace: what this machine can take now
On for: project /home/you/shop
Machine: 14.9 GB of RAM, 16 cores
Reserved for the system: 3.7 GB
Free memory: 4.9 GB + 1.8 GB from zram = 6.7 GB effective
...
Subagents: 3 running, 0 about to start, limit 6 (at most 8) → one more fits
  Why: there is room
  Each subagent counts as 1.0 GB
Heavy commands: 0 running, 0 about to start, at most 4 → another may start
  Why: there is a turn
```

En un chat, escribe `/agent-peace on`. Desde una terminal, di dónde:

```sh
agent-peace on --project   # esta carpeta y lo que contiene, se recuerda
agent-peace on --all       # todo
agent-peace status         # dónde está encendida y qué aguanta la máquina
```

| Alcance | Cómo | Qué hace |
|---|---|---|
| Este chat | `/agent-peace on` | Controla las llamadas de este chat y sus subagentes. Se olvida al cerrar el chat. |
| Este proyecto | `on --project` | Controla las llamadas de los chats que trabajan en esa carpeta o dentro de ella. |
| Todo | `on --all` | Controla todos los chats y además gestiona los ajustes compartidos (abajo). |

Sea cual sea el alcance, las cuentas miran la máquina entera, porque los límites son de ella. Los chats fuera
del alcance nunca se frenan ni se cambian.

Solo `--all` toca lo que comparten todos los chats: un servicio de usuario que pone un techo de memoria
(`MemoryHigh`) y un peso de CPU a la unidad donde corren tus agentes, `max_concurrency` en `subagents.json` y
el registro de lo que de verdad gastan tus comandos pesados.

### Qué controla

- **Subagentes**: empieza otro si cabe en la memoria libre que queda después de una reserva para el sistema, y
  la máquina no está bajo presión, caliente ni con poca batería.
- **Comandos pesados** (pruebas, compilaciones, `docker build`): van por turnos. Un segundo empieza cuando los
  que corren dejan memoria y núcleos suficientes.

Una llamada frenada espera hasta 20 segundos. Después el agente recibe un rechazo sobre el que puede actuar,
por ejemplo:

```
agent-peace: No turn for another heavy command now (1 running or about to start): a heavy job is 4 s old;
what it takes is unknown until 10 s. Continue with other work and retry when a running one ends; never work
around it.
```

Las reglas y los números están en [cómo funciona](docs/how-it-works.md) (en inglés).

## Lo que nunca hace

- Nunca mata ni pausa tus procesos. Solo decide si algo nuevo puede empezar. (Con `--all`, el techo de memoria
  puede hacer que los agentes vayan más lentos.)
- Nunca detiene tu trabajo por un fallo suyo: si falta, está roto o tarda, la llamada pasa.
- Sin red y sin telemetría. No guarda los comandos ni sus argumentos.

## Reportar un problema

```sh
agent-peace report           # o /agent-peace report en un chat
```

Escribe `~/agent-peace-report.txt` y no envía nada. El archivo (en inglés) dice tu sistema, memoria y núcleos,
cuántas llamadas pasaron, esperaron o fueron rechazadas y por qué; sin nombres, comandos ni carpetas. Léelo y
pégalo en una [incidencia nueva](https://github.com/Jaed69/agent-peace/issues/new?template=report.md). Las
incidencias son públicas.

## Deshacer

```sh
agent-peace off              # o: off --project, off --all
agent-peace uninstall        # apaga todo y devuelve lo que cambió
```

`uninstall --dry-run` muestra lo que haría. Tus ajustes opcionales en `~/.config/agent-peace/` se quedan, y
también la copia que `go install` dejó en la carpeta de binarios de Go.

## Más

- [Cómo funciona](docs/how-it-works.md) · [Ajustes](docs/configuration.md) · [Confianza](docs/trust.md)
- [Estado, costos medidos y límites](docs/status.md) · [Cambios](CHANGELOG.md)
- [Cómo contribuir](CONTRIBUTING.md) · [Seguridad](SECURITY.md) · [Licencia MIT](LICENSE)
