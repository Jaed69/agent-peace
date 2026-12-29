# agent-peace

**Evita que muchos agentes de programación te congelen la laptop: decide cuándo puede empezar otro subagente u otro comando pesado.**

[English](README.md)

Si pides trabajo a varios agentes a la vez, cada uno lanza subagentes, pruebas y compilaciones. Ninguno sabe
qué están haciendo los demás, así que la memoria se acaba y el escritorio deja de responder. agent-peace mira
la máquina justo antes de cada lanzamiento y lo deja pasar o lo hace esperar.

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

La herramienta responde en inglés.

> **Antes de instalar.** Necesita Linux con systemd y cgroup v2. Hoy solo funciona con
> [pi](https://github.com/earendil-works/pi) y [Gentle Shell](https://github.com/Gentleman-Programming/gentle-shell). Está **apagada hasta que la enciendas**. Es un
> proyecto personal, compartido tal como está, sin soporte garantizado. Lee [qué escribe y qué podría salir
> mal](docs/trust.md) y [qué está comprobado](docs/status.md) (en inglés).

## Instalar

Con Go 1.23 o más nuevo:

```sh
go install github.com/Jaed69/agent-peace@latest
"$(go env GOPATH)/bin/agent-peace" install
```

`install` no necesita root. Copia el programa a `~/.local/bin/agent-peace` y agrega la extensión a tu agente.
No enciende nada. Las sesiones nuevas de pi la cargan; las abiertas, al reiniciarlas. `install --dry-run`
muestra los cambios sin hacerlos. Si tu terminal no encuentra `agent-peace`, agrega `~/.local/bin` a tu `PATH`.

## Encender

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

## Qué controla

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
