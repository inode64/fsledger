# fsledger

**Averigua qué archivo cambió, quién lo cambió y cómo recuperarlo.**

[English](README.md) | [Español](README.es.md)

fsledger vigila los archivos que elijas de un servidor Linux, como `/etc` o un sitio web. Guarda sus versiones en Git
y registra el usuario y el programa que hay detrás de cada cambio, incluso a través de `sudo`, cuando Linux lo
permite saber. No hay servidor, agente ni base de datos que montar: un servicio y una orden.

![Una sesión de terminal: el historial de Git de fsledger indica que alice editó sshd_config, la diferencia muestra
que puso PermitRootLogin a yes y fsledger restore recupera el archivo anterior](assets/demo.svg)

En esta sesión, en Debian 13, alice permitió con `sudo` que root entrara por SSH. fsledger dice quién lo hizo, enseña
la línea que cambió y recupera el archivo anterior. Si no puede identificar a quien escribe, lo anota como desconocido
y conserva el cambio igualmente.

## Inicio rápido

En Debian 12 o posterior y Ubuntu 24.04 o posterior, en x86-64:

```sh
curl -fLO https://github.com/inode64/fsledger/releases/download/v1.2.0/fsledger_1.2.0_amd64.deb
sudo apt install ./fsledger_1.2.0_amd64.deb
sudo rm /etc/fsledger/services/web-polling.yaml    # un ejemplo que necesita tus datos de correo
sudo systemctl enable --now fsledger
```

Ya está registrando `/etc`. Cambia un archivo de ese directorio, espera unos segundos y míralo:

```sh
sudo git -C /var/lib/fsledger/repos/system log -p -1
```

Git guarda el contenido de lo que vigilas, secretos incluidos, en un directorio en el que solo entra root: lee
[Protección de datos](#protección-de-datos) antes de añadir más rutas. Para arm64, otras distribuciones y compilar
desde el código, consulta [Instalación](#instalación), y [Configuración](#configuración) para recibir avisos y vigilar
un sitio web.

fsledger funciona a diario en los servidores en producción que mantiene su autor. El [registro de
cambios](CHANGELOG.md) cuenta qué cambia en cada versión, y [SECURITY.md](SECURITY.md) cómo comunicar una
vulnerabilidad en privado. Para comprobar también la salud de tus servicios, consulta
[Sermo](https://github.com/inode64/Sermo).

## Contenido

- [Por qué fsledger](#por-qué-fsledger)
- [Para qué sirve](#para-qué-sirve)
- [Qué aporta](#qué-aporta)
- [Detección de malware y respuesta a incidentes](#detección-de-malware-y-respuesta-a-incidentes)
- [Comparación con herramientas similares](#comparación-con-herramientas-similares)
- [Arquitectura](#arquitectura)
- [Requisitos](#requisitos)
- [Instalación](#instalación)
- [Primeros pasos](#primeros-pasos)
- [Configuración](#configuración)
- [Uso diario](#uso-diario)
- [Integración con otras herramientas](#integración-con-otras-herramientas)
- [Protección de datos](#protección-de-datos)
- [Licencia](#licencia)

## Por qué fsledger

La mayoría de los verificadores de integridad te dicen que un archivo cambió. fsledger
además te enseña cómo cambió y quién lo cambió cuando Linux puede saberlo, y te devuelve
la versión anterior.

- **Toda la respuesta en una sola herramienta.** Qué cambió y cuándo, el contenido de antes
  y de después en Git, y el usuario y el proceso observados.
- **Nada más que desplegar.** Dos binarios estáticos y un catálogo local: sin gestor de
  agentes, indexador, servidor de base de datos ni panel. Publica el historial en el
  servidor Git que ya usas.
- **Deja tu sistema como estaba.** No añade `.git` a tus directorios y usa Audit de forma
  pasiva: nunca instala reglas ni toma el control de auditd.
- **Pensado para servidores en producción.** Detección en tiempo real con fanotify e
  inotify, reconciliación para lo que los eventos no ven, recorridos programados para
  árboles grandes y sistemas de archivos remotos, y colas que sobreviven a los reinicios.
- **Avisos sin ruido.** Notificaciones agrupadas, filtros por usuario, comando o ruta,
  commits diferidos para archivos que cambian a menudo e informes programados.
- **Recuperación incluida.** Compara versiones y restaura una en un directorio aparte o
  en su sitio.

## Para qué sirve

- **Investigar posibles infecciones.** Identifica scripts inesperados, archivos de la
  aplicación alterados o cambios de configuración de arranque en las rutas que vigilas.
- **Entender un cambio de configuración.** Conserva versiones de `/etc` y de la
  configuración de tus aplicaciones para comparar el estado anterior y el actual.
- **Vigilar sitios web y servicios.** Detecta cambios de contenido, tipo de archivo,
  destino de enlaces, permisos y propietarios respecto a la observación anterior.
- **Revisar actividad sin seguir cada evento.** Recibe avisos agrupados o informes
  programados con las rutas afectadas y los cambios observados.
- **Separar necesidades por servicio.** Guarda en Git la configuración que quieres
  versionar y usa inventarios de metadatos para árboles cuyo contenido no necesitas
  archivar.
- **Compartir un historial fuera del servidor.** Publica los repositorios en tu
  servidor Git y, si lo habilitas expresamente, aplica cambios de una rama de confianza.

## Qué aporta

- **Historial automático en Git.** Cada repositorio conserva una copia independiente
  de sus fuentes, con commits agrupados y rutas reconocibles. No añade `.git` a los
  directorios de las aplicaciones.
- **Vigilancia de integridad.** Compara cada observación con la anterior: hash del
  contenido, tipo de archivo, destino de enlaces, permisos y propietarios. SHA256 es el
  algoritmo predeterminado.
- **Contexto para investigar.** Utiliza la información disponible de fanotify, `/proc`
  y Linux Audit para enriquecer los cambios con usuario y proceso. Si no puede identificar
  al actor, sigue registrando el cambio como desconocido.
- **Detección adaptada al entorno.** Combina fanotify, inotify y reconciliación, o utiliza
  escaneos por intervalo o cron cuando prefieres un recorrido programado.
- **Control del ruido.** Filtra avisos por usuario, comando o ruta, agrupa notificaciones
  y aplaza commits de cambios frecuentes sin perder la última versión observada pendiente.
- **Avisos e informes.** Envía alertas por correo o Slack y resúmenes programados por
  correo. Las colas pendientes sobreviven a los reinicios.
- **Recuperación de versiones registradas.** Consulta diferencias en Git, previsualiza
  una restauración y extrae una versión anterior a otro directorio antes de decidir
  qué devolver al servicio.
- **IA opcional.** Añade resúmenes a los commits o a los informes, con selección de rutas
  y reglas de ocultación antes de enviar información al proveedor.
- **Deduplicación opcional.** Un servicio aparte hace que los archivos idénticos compartan
  sus bloques en btrfs o XFS con reflink, como duperemove, sin cambiar su contenido.
- **Operación desde la CLI.** Valida la configuración, consulta el estado, diagnostica
  capacidades, lanza escaneos completos y restaura versiones registradas. Incluye integración
  con OpenRC y systemd.

## Detección de malware y respuesta a incidentes

Una escritura inesperada puede ser la primera señal visible de un sitio web o servicio
comprometido. fsledger facilita detectarla e investigarla: los avisos identifican las
rutas afectadas, las comprobaciones de integridad las comparan con la observación anterior
y el historial Git permite revisar el contenido registrado antes y después del cambio.
La comparación de hashes y atributos permite señalar cambios inesperados sin conocer
previamente la familia de malware o la vulnerabilidad implicada.

| Cambio observado | Qué aporta fsledger |
| --- | --- |
| Aparece un script en un directorio web vigilado | Registra el alta y puede enviar un aviso de cambio. |
| Se modifica código PHP o JavaScript | Registra diferencias de hash; los perfiles Git también conservan el contenido. |
| Cambian tareas cron, servicios o claves SSH | Registra cambios de contenido y permisos, y el usuario/proceso. |

Estas señales requieren investigación: un despliegue legítimo puede producir los mismos
tipos de cambios. Un commit Git o un aviso entregado no significan que un cambio sea
legítimo, y el historial Git puede contener tanto versiones maliciosas como legítimas.

### Ejemplo: PHP2Shell

El [artículo de Aikido sobre PHP2Shell][php2shell] trata las CVE-2026-109618 y CVE-2026-109619.
El [aviso de PHP del 21 de octubre de 2026][php-security] confirma vulnerabilidades críticas
de ejecución remota de código y enumera las correcciones. Aplica las actualizaciones de
seguridad correspondientes de PHP o de tu distribución; instalar fsledger no cierra esas
vulnerabilidades.

Como escenario ilustrativo, imagina que un atacante consigue ejecutar código y después
escribe una web shell en un árbol `/srv/www` vigilado o modifica un archivo PHP existente.
Si fsledger observa esa escritura, puede registrar el cambio, avisar a tu equipo y
conservar el contenido en un perfil Git. Las diferencias registradas muestran qué cambió
en el archivo, aunque su nombre parezca normal.
El ejemplo ilustra la vigilancia de archivos; no describe un detector específico de esas
CVE ni afirma cómo se han explotado.

### Prepara una vigilancia útil antes del incidente

1. **Parte de un estado confiable.** Revisa un despliegue limpio antes de empezar a
   vigilarlo: el [primer inventario](#integridad) es el estado con el que se comparan los
   cambios posteriores. Empezar a vigilar un servidor ya infectado registra como normal el
   estado infectado. Revisa los cambios que produce cada despliegue.
2. **Elige rutas según la evidencia que necesitas.** Incluye el código de la aplicación
   y la configuración relevante, las tareas programadas y las claves de acceso.
   Considera también los directorios de subidas: excluir un árbol escribible completo
   puede ocultar scripts inesperados. Usa un perfil DB cuando guardar el contenido
   exponga secretos o consuma demasiado espacio, y revisa las
   [exclusiones y rutas reservadas](#protección-de-datos).
3. **Activa avisos oportunos y comprueba su entrega.** Usa `watch.backend: auto`, mantén
   activas las reconciliaciones y los escaneos completos de hashes, y conserva
   `integrity.hash.on_event: true`. Selecciona un destino configurado en `notifications.use`
   e incluye `change`, `error` y `recovery` en `notifications.events`.
   Consulta `fsledger doctor` y `fsledger status`, y comprueba que un cambio controlado
   genera un aviso. El ejemplo nocturno `web-polling` comunica los cambios de archivos
   en su informe programado; no está configurado para avisar de ellos de forma inmediata.
4. **Conserva evidencia fuera del servidor afectado.** Publica el historial Git en un
   remoto privado y protege las copias de seguridad y las notificaciones por separado.
   El estado local y un remoto Git escribible no son inalterables: un atacante con
   suficientes privilegios puede modificar evidencias o detener la vigilancia.
   La publicación copia el historial Git, no el catálogo de integridad completo.
5. **Investiga antes de restaurar.** Preserva la evidencia y aísla el servicio afectado.
   Revisa los avisos y los informes de las rutas afectadas; con el daemon detenido, `verify`
   vuelve a escanear todas las fuentes y registra en el catálogo los cambios aún no
   observados. En perfiles Git, revisa el historial
   y [extrae una versión verificada a otro directorio](#uso-diario). Corrige la vía de entrada
   antes de devolver el servicio a producción. Restaurar archivos registrados no elimina
   todos los archivos maliciosos añadidos ni demuestra que el servidor esté limpio;
   los perfiles DB no conservan contenidos que restaurar.

fsledger aporta evidencia sobre cambios observados en el sistema de archivos. No bloquea
peticiones de explotación ni la ejecución de procesos, no clasifica archivos como malware
ni elimina infecciones. Un ataque que solo utilice memoria, lea secretos o cambie datos
fuera de las rutas vigiladas puede no dejar evidencia en fsledger. La detección también
depende de las exclusiones, la cobertura de los detectores, los horarios de escaneo y la
entrega de avisos. Combínalo con actualizaciones, mínimos privilegios, protección de la
aplicación, logs y copias de seguridad independientes.

## Comparación con herramientas similares

Cada herramienta cubre una parte de la misma necesidad. Este resumen sigue la
documentación pública de cada proyecto en octubre de 2026; compruébala para la versión
que uses.

| Herramienta | Tiempo real | Quién lo cambió | Contenido anterior | Avisos | Servidor | Plataformas |
| --- | --- | --- | --- | --- | --- | --- |
| **fsledger** | Sí | Si Linux lo indica | Git, con restauración | Correo, Slack, informes | No | Linux |
| [FIM][achiefs-fim] | Sí | Con auditd | No (historial de eventos) | Vía indexador | No | Linux, macOS, Windows |
| [Wazuh FIM][wazuh-fim] | Sí | Who-data (Audit) | Diffs de texto | Servidor Wazuh | Sí | Linux, Windows, macOS y otros |
| [AIDE][aide] | No | No | No | Informes | No | Tipo Unix |
| [etckeeper][etckeeper] | No | No | `/etc` en Git | No | No | Tipo Unix |
| [gitwatch][gitwatch] | Sí | No | Git | No | No | Linux, macOS |

fsledger obtiene el usuario y el proceso de fanotify, `/proc` y las reglas de Audit que ya
tengas, sin instalar ninguna; un escritor que no puede identificar queda como desconocido
y el cambio se conserva igualmente. Wazuh añade sus propias reglas de Audit para who-data,
y FIM necesita auditd.

**FIM** y **Wazuh FIM** encajan en entornos mixtos con Linux, Windows y macOS, o en equipos
que ya reúnen los eventos de seguridad en un indexador o un SIEM. fsledger puede funcionar
junto a ellos en los servidores Linux para conservar contenidos y puntos de recuperación.

**AIDE** encaja si quieres verificaciones periódicas frente a una referencia que inicializas
y actualizas de forma explícita, mientras que fsledger compara cada observación con la
anterior y registra cada cambio que observa.

**etckeeper** encaja si te basta el historial de `/etc` y su relación con las actualizaciones
de paquetes, y **gitwatch** si quieres commits automáticos de un directorio de trabajo al
guardar archivos.

**fsledger** encaja en servidores Linux donde quieres, con una sola herramienta autónoma,
saber qué cambió, revisar y recuperar el contenido anterior, ver quién lo hizo cuando es
posible y recibir avisos agrupados, sin mantener un servidor ni un indexador. Los perfiles
Git y DB pueden vigilar las mismas fuentes: contenido donde quieres historial y solo
metadatos donde el contenido es secreto o demasiado grande para archivarlo.

## Arquitectura

fsledger organiza el seguimiento alrededor de tus servicios: eliges qué vigilar,
qué conservar y cómo recibir los resultados. Puedes empezar con un solo directorio
y añadir perfiles con políticas distintas a medida que lo necesites.

```mermaid
flowchart LR
    sources["Configuración y archivos"] --> ledger["fsledger: detecta y organiza"]
    ledger --> history["Git: historial de contenido"]
    ledger --> catalog["Catálogo: estado e integridad"]
    ledger --> alerts["Avisos e informes opcionales"]
    history --> remote["Publicación Git opcional"]
```

**Un historial separado de las aplicaciones.** Los repositorios Git guardan sus propias
copias; desde Linux 5.18, las copias de trabajo de los archivos grandes comparten los
bloques de las fuentes cuando ambas están en un mismo sistema de archivos btrfs o XFS
(reflink). Los perfiles DB conservan metadatos, sin duplicar el contenido de los archivos.
Ambos mantienen un catálogo de integridad. La vigilancia no modifica las fuentes salvo
que habilites expresamente la sincronización bidireccional. La CLI también permite
restaurar archivos cuando lo solicitas. La deduplicación, si la usas, es un servicio
aparte que solo cambia cómo comparten sus bloques los archivos idénticos.

**Continuidad para el trabajo diario.** La vigilancia detecta eventos y las reconciliaciones
contrastan el estado del disco. Un archivo inestable conserva su última copia válida
mientras los demás pueden avanzar. Las notificaciones pendientes se guardan de forma
duradera y un fallo de publicación remota permite seguir creando historial local.

**Control por repositorio.** Cada perfil organiza sus copias y operaciones Git en orden,
mientras distintos repositorios pueden trabajar concurrentemente. Un presupuesto común
limita el trabajo de escaneo. La preparación de informes y el envío de avisos se ejecutan
fuera del trabajo de copia y commits.

El servicio `fsledgerd` mantiene la vigilancia y la CLI `fsledger` permite administrarlo.
Git conserva el historial y un catálogo local Pebble guarda el inventario y el trabajo
pendiente. No necesitas un servidor de base de datos adicional.

## Requisitos

- **Linux** para ejecutar el daemon y la CLI.
- **Git 2.36 o posterior** para los repositorios de contenido: las versiones anteriores no
  sincronizan los commits con el disco ni tienen `git cat-file --batch-command`, con el que los
  resúmenes de IA y los cambios entrantes leen los contenidos.
- **Go 1.27.5 o posterior y Make** para compilar desde el código fuente. Los binarios
  de producción se construyen sin CGO y no necesitan Go instalado para ejecutarse.
- Permisos de lectura sobre las fuentes y de escritura sobre las rutas de estado.
  fanotify puede necesitar privilegios adicionales; el modo automático dispone de
  alternativas con inotify y polling.
- Acceso a un remoto Git, un transporte de notificaciones o un proveedor de IA solo
  si activas esas funciones. Los calendarios con zona horaria necesitan sus datos IANA.

## Instalación

**Revisa los perfiles antes del primer arranque.** La configuración predeterminada carga
ambos ejemplos. `system` guarda archivos de configuración en Git. `web-polling` escanea
`/srv/www` cada noche y activa avisos e informes por correo. Configura
[email-ops](examples/notifiers/email-ops.yaml) antes de usarlo. Para arrancar solo con
`system`, indica `repositories: [services/system.yaml]` dentro de `paths` en
`/etc/fsledger/fsledger.yaml`. Consulta [Primeros pasos](#primeros-pasos) para validar la selección.

### Paquetes precompilados para Linux x86_64 y arm64

Cada [release de GitHub](https://github.com/inode64/fsledger/releases) publicada adjunta,
después de superar las comprobaciones del proyecto:

- `fsledger_<versión>_amd64.deb` y `fsledger_<versión>_arm64.deb` para Ubuntu y Debian;
- `fsledger-<tag>-linux-x86_64.tar.gz` y `fsledger-<tag>-linux-arm64.tar.gz` para otras
  distribuciones, con los dos binarios, los manuales, los ejemplos de configuración, los
  archivos de servicio de systemd y OpenRC y la [descripción para MCP](#servidor-mcp);
- `fsledger-linux-<arq>` y `fsledgerd-linux-<arq>`, los ejecutables sueltos, donde `<arq>`
  es `x86_64` o `arm64`;
- los mismos assets compilados para CPUs más recientes, con su nivel en el nombre, como
  `fsledger_<versión>_amd64v3.deb`, `fsledger-<tag>-linux-x86_64-v3.tar.gz` y
  `fsledger-linux-x86_64-v3`: los niveles x86-64 `v2`, `v3` y `v4`, y ARMv8.1 como
  `arm64v8.1` y `arm64-v8.1`;
- `LICENSE` y `SHA256SUMS`.

Los binarios incluyen el tag de la release en `--version` y se compilan sin CGO. Los assets
sin nivel usan el nivel base de cada arquitectura, así que también funcionan en CPUs
antiguas: `GOAMD64=v1` en x86-64 y ARMv8.0 en arm64. Los demás usan las instrucciones de su
nivel de microarquitectura: no arrancan en una CPU que no las tenga, y su `.deb` se niega a
instalarse en ella. ARMv8.1 añade las operaciones atómicas LSE, lo único de los niveles ARM
posteriores que usa Go. Para ver qué admite tu CPU:

```sh
/lib64/ld-linux-x86-64.so.2 --help | grep supported    # niveles x86-64
grep -qw atomics /proc/cpuinfo && echo ARMv8.1          # arm64
```

Descarga `SHA256SUMS` junto con los assets que necesites y verifícalos antes de usarlos:

```sh
sha256sum --check --ignore-missing SHA256SUMS
```

#### Ubuntu y Debian

```sh
sudo apt install ./fsledger_1.2.0_amd64.deb    # o fsledger_1.2.0_amd64v3.deb, fsledger_1.2.0_arm64.deb
sudoedit /etc/fsledger/fsledger.yaml
sudo fsledger check
sudo systemctl enable --now fsledger
```

El paquete necesita Git 2.36 o posterior, disponible desde Ubuntu 24.04 y Debian 12.
Instala los dos binarios, los manuales, el autocompletado de bash, las unidades de systemd y la
configuración de ejemplo en `/etc/fsledger`, que las actualizaciones no sobrescriben una vez
editada. No habilita ni arranca los servicios; una actualización solo reinicia los que están en marcha.
`apt remove` conserva `/var/lib/fsledger` y `/var/log/fsledger`, que guardan el historial
registrado, y `apt purge` borra además la configuración.

#### Otras distribuciones

```sh
tar -xzf fsledger-v1.2.0-linux-x86_64.tar.gz
cd fsledger-v1.2.0-linux-x86_64
sudo install -m 0755 fsledger /usr/bin/fsledger
sudo install -m 0755 fsledgerd /usr/sbin/fsledgerd
```

Copia `examples/` a `/etc/fsledger` conservando sus permisos `0700` y `0600`, los manuales
de `man/`, `mcp-programs/fsledger.yml` a `/usr/share/mcp-programs`,
`bash-completion/fsledger` a `/usr/share/bash-completion/completions` y la unidad de `systemd/`
o los scripts de `openrc/`, como hacen `make install`, `make install-systemd` y `make install-openrc`.
Revisa la configuración como se indica en [Primeros pasos](#primeros-pasos) antes de ejecutar
el daemon.

### Gentoo

El [overlay inode64](https://github.com/inode64/inode64-overlay), que está en la lista oficial de repositorios, tiene la
última versión. Como root (en arm64, escribe `~arm64`):

```sh
emerge --ask --noreplace app-eselect/eselect-repository dev-vcs/git
eselect repository enable inode64-overlay
emaint sync -r inode64-overlay
echo 'app-forensics/fsledger ~amd64' >> /etc/portage/package.accept_keywords/fsledger
emerge --ask app-forensics/fsledger
```

Instala los dos binarios, los manuales, el autocompletado de bash, las unidades de systemd, el script
de OpenRC y la configuración de ejemplo en `/etc/fsledger`. No habilita ni arranca el servicio: sigue
con `fsledger check` y los últimos pasos de [OpenRC](#openrc) o [systemd](#systemd), sin las órdenes `make`.

Eso instala la última versión. Para compilar en su lugar la rama `main` actual, acepta `app-forensics/fsledger **`.

### Compilación desde el código fuente

```sh
git clone https://github.com/inode64/fsledger.git
cd fsledger
make build
sudo make install
```

La instalación añade los dos binarios, los manuales, el autocompletado de bash y los ejemplos de
configuración.
No sobrescribe los archivos de configuración que ya existen ni arranca el servicio.
Los destinos predeterminados son `/usr/bin/fsledger`, `/usr/sbin/fsledgerd` y
`/etc/fsledger`. Puedes ajustarlos mediante `PREFIX`, `SYSCONFDIR` y las demás
variables de instalación del [Makefile](Makefile); `DESTDIR` permite preparar un paquete.

Make usa `GOAMD64=v1` por defecto para conservar compatibilidad con CPUs x86-64 antiguas.
Puedes identificar una compilación con `make build VERSION=v1.2.3` y consultar el
resultado mediante `fsledger --version`.

Para desarrollar, instala Go, Python 3, Node.js y pnpm 12.
Ejecuta `make tools` y `make check`. El segundo incluye `make deadcode`,
que analiza los dos binarios juntos y detecta funciones inaccesibles, auxiliares de prueba sin
uso y funciones que solo usan las pruebas. `make lint-production` busca declaraciones y
parámetros sin uso en el código de producción. `make check` ejecuta cuatro pasos a la vez, o uno
a uno con `GATE_JOBS=1`, y reinstala las herramientas cuando cambian sus versiones.

### OpenRC

Después de `make install`, instala el script de arranque y sus ajustes:

```sh
sudo make install-openrc
sudoedit /etc/fsledger/fsledger.yaml
sudo rc-service fsledger checkconfig
sudo rc-update add fsledger default
sudo rc-service fsledger start
sudo rc-service fsledger status
```

Puedes elegir otro YAML en `/etc/conf.d/fsledger` mediante `fsledger_config`.
Para aplicar cambios de configuración, ejecuta `sudo rc-service fsledger restart`.

### systemd

Después de `make install`, instala las unidades:

```sh
sudo make install-systemd
sudoedit /etc/fsledger/fsledger.yaml
sudo fsledger check
sudo systemctl daemon-reload
sudo systemctl enable --now fsledger
sudo journalctl -u fsledger -f
```

Para aplicar cambios de configuración, ejecuta `sudo systemctl restart fsledger`.
La [unidad incluida](packaging/fsledger.service) arranca tras los sistemas de archivos locales y
remotos y restringe las rutas escribibles; si personalizas el almacenamiento o habilitas escrituras
en las fuentes, adapta su configuración. La deduplicación tiene [su propia unidad](#deduplicación).

### Actualización

Descarga o revisa la nueva versión del código, vuelve a compilar e instala los binarios
con `sudo make install-bin install-man install-completion install-mcp`. Así se actualizan los binarios,
los manuales, el autocompletado de bash y la descripción para MCP sin añadir perfiles de ejemplo.
Actualiza las unidades de systemd con `sudo make install-systemd`, seguido de
`sudo systemctl daemon-reload`, o el script de OpenRC con `sudo make install-openrc`. No uses
`sudo make install` para actualizar: repone los perfiles de ejemplo que hayas borrado, y el daemon
los carga si su directorio está en `paths.repositories`.
Valida el YAML con la CLI nueva y reinicia el servicio
para que use el nuevo ejecutable. Conserva la versión anterior para poder revertir
una actualización si lo necesitas.

Con el paquete `.deb`, instala la nueva release con `sudo apt install ./fsledger_<versión>_amd64.deb`:
conserva tu configuración y reinicia el servicio si está en marcha.

En Gentoo, ejecuta `emerge --ask --update app-forensics/fsledger` y reinicia el servicio. Portage deja
sus cambios de `/etc/fsledger` pendientes de `dispatch-conf` o `etc-update`: rechaza ahí los perfiles de
ejemplo que hayas borrado.

## Primeros pasos

Revisa la configuración principal y los perfiles antes del primer arranque:

```sh
sudoedit /etc/fsledger/fsledger.yaml
sudoedit /etc/fsledger/services/system.yaml
sudo fsledger check -c /etc/fsledger/fsledger.yaml
sudo fsledger doctor -c /etc/fsledger/fsledger.yaml
```

`check` valida las opciones y las rutas seleccionadas. Si indicas un puerto en el DSN
de correo, el webhook de Slack, el endpoint de IA o la URL de Git, debe estar entre
1 y 65535. Una validación correcta no garantiza que el servicio remoto esté accesible.

`doctor` comprueba las capacidades del entorno y muestra los detectores disponibles.
Para una primera ejecución en primer plano, con el servicio detenido:

```sh
sudo fsledger run -c /etc/fsledger/fsledger.yaml
```

Detén esa ejecución antes de iniciar el servicio OpenRC o systemd. El daemon prepara
automáticamente los repositorios y, por defecto, realiza un escaneo inicial; con el
catálogo vacío registra cada entrada como creada (consulta [Integridad](#integridad)).
Un perfil de polling con `on_start: false` espera a su horario.

Con el servicio activo puedes consultar su estado y el historial de `system`:

```sh
sudo fsledger status
sudo git -C /var/lib/fsledger/repos/system log --stat
sudo git -C /var/lib/fsledger/repos/system log -p -- etc/ssh/sshd_config
```

Las rutas del mirror conservan la estructura desde `/`: por ejemplo,
`/etc/ssh/sshd_config` se guarda como `etc/ssh/sshd_config` dentro del repositorio.
Puedes consultar y extraer versiones con las herramientas habituales de Git.

## Configuración

La configuración principal reúne las políticas comunes y señala dónde cargar los perfiles.
Cada repositorio puede ajustar sus propias opciones. Los campos omitidos heredan el valor
global y los campos desconocidos se rechazan para detectar errores de configuración.

### Rutas y perfiles reutilizables

Un archivo principal mínimo:

```yaml
paths:
  repositories: [services]
runtime: /run/fsledger
storage:
  path: /var/lib/fsledger/repos
```

Un perfil `services/system.yaml` para versionar configuración:

```yaml
type: git
paths:
  - /etc
  - /usr/src/linux/.config
  - /var/spool/fcron/*.orig
notifications:
  use: []
```

Las rutas de los perfiles son relativas al YAML principal. En un directorio, fsledger
solo carga los archivos `.yaml` y `.yml` del primer nivel. Tanto `system.yaml` como
`system.yml` dan nombre al repositorio `system`, por lo que conservar ambos produce
un error de nombre duplicado. Puedes indicar expresamente un archivo con otro sufijo.
Por ejemplo, `repositories: [services/system.conf]` carga el archivo YAML con el
nombre `system.conf`.

Ejecuta `fsledger check` tras cada corrección. Una vez cargados los archivos, fsledger
valida los notificadores y los perfiles de IA por orden de nombre dentro de cada grupo.
También recorre los repositorios por nombre al validar sus ajustes de IA e informes.
Si un informe apunta a un destino inexistente, el error identifica al repositorio y al destino.

Las fuentes son rutas absolutas o patrones sobre ellas.
Las entradas ausentes se omiten sin error y se incorporan cuando aparecen en una nueva
reconciliación. Una entrada o un patrón que no se puede leer (permiso denegado, error de E/S,
handle obsoleto, bucle de symlinks) también se omite, pero nunca se toma por borrado: el demonio
conserva lo que registró ahí, y `verify` se niega a ejecutarse hasta que vuelva a poder
leerse. Las rutas que siga encontrando un patrón ilegible en parte se mantienen seleccionadas.
Del mismo modo, se registran los puntos de montaje que contienen una fuente o están
dentro de una, también entre reinicios: mientras no hay nada montado en uno de ellos, el
repositorio espera en lugar de registrar su árbol como borrado, envía un aviso de error y
`status` muestra el punto en `unmounted_paths`. Se reanuda cuando vuelve a haber cualquier
sistema de archivos montado ahí, aunque sea otro distinto o uno vacío, y registra lo que
contiene, borrados incluidos, mientras Git conserva el historial; `verify --forget-unmounted`
olvida un punto que ha desaparecido para siempre. Los sistemas de archivos volátiles, como
tmpfs, y los montajes FUSE o eCryptfs que hacen los propios usuarios no se registran, así que
desmontar uno dentro de una fuente cuenta como borrado. Cualquier otro sistema de archivos montado durante un
tiempo, como una imagen montada por loop, una instantánea o un home de systemd-homed, hace
esperar al repositorio cuando se desmonta: excluye su punto de montaje. Conviene poner los
volúmenes extraíbles o automontados en repositorios propios. La selección admite `*`, `?` y `[...]` dentro de cada componente;
los patrones recursivos `**` se reservan para exclusiones y otros filtros que los admiten.

Puedes usar `${HOST}` o `$HOST` en valores y claves YAML. Se sustituyen por la variable
de entorno `HOST` o, si no está definida, por el hostname del sistema.
Consulta la [configuración completa de ejemplo](examples/fsledger.yaml) para añadir
perfiles de exclusión, notificadores y plantillas reutilizables.

### Vigilancia continua o programada

`watch.backend: auto` selecciona detectores según las capacidades disponibles y mantiene
reconciliaciones. Un evento nombra la ruta que usó el programa: un archivo escrito a través de uno
de sus enlaces duros aparece al momento con ese nombre, y con los demás en la siguiente reconciliación.

Para recorrer un árbol en un horario concreto, usa un perfil DB con polling:

```yaml
type: db
paths: [/srv/www]
watch:
  backend: polling
  reconcile:
    schedule: "15 3 * * *"
    timezone: UTC
    on_start: false
    on_stop: false
integrity:
  hash:
    full_scan_schedule: "15 3 * * *"
    full_scan_timezone: UTC
```

El ejemplo realiza el recorrido y el hash completo a las 03:15 UTC. Puedes elegir
intervalos o expresiones cron de cinco campos. Para ejecutar ambos escaneos a las
03:15 de Madrid, asigna `Europe/Madrid` a `watch.reconcile.timezone` y a
`integrity.hash.full_scan_timezone`. Los informes usan su propia zona, `reports.timezone`.
Las tres opciones usan UTC por defecto. No incluyas `TZ=` ni `CRON_TZ=` en el cron.

Los escaneos y los informes usan la misma sintaxis cron. Estos ejemplos usan UTC.

| Horario | Ejecuciones diarias |
| --- | --- |
| `*/5 3 * * *` | Cada cinco minutos desde las 03:00 hasta las 03:55 |
| `0-5 3 * * *` | Cada minuto desde las 03:00 hasta las 03:05 |
| `5,15 3 * * *` | A las 03:05 y a las 03:15 |

Ejecuta `fsledger check` antes de reiniciar. Rechaza los rangos que empiezan por
un comodín, como `*-5`, y las listas con valores ausentes, como `5,,15`.

Un recorrido programado observa el estado que existe al ejecutarse, por lo que
no recoge cambios que aparezcan y desaparezcan
entre escaneos. El [perfil nocturno completo](examples/services/web-polling.yaml)
añade avisos e informes por correo.

En `fsledger status`, `scan.skipped` suma las ejecuciones de cron omitidas en los
escaneos ordinarios y completos desde el arranque del daemon. Tras una pausa larga,
el daemon limita cuántas ejecuciones pasadas cuenta. Si `scan.skipped_approximate`
vale `true`, el total indica un mínimo hasta el próximo reinicio. Los escaneos
por intervalos no se suman a este contador.

### Integridad

Los repositorios Git y DB mantienen un inventario de hashes y atributos. Cada observación
se compara con la anterior: una diferencia en el hash del contenido, el tipo de archivo, el
destino de un enlace, los permisos o el propietario (`hash`, `type`, `target`, `mode`, `uid`,
`gid`) se registra como cambio. Otros atributos (el tamaño, `ctime`, `atime`, `btime`, el inodo)
se guardan en el inventario pero nunca producen un cambio por sí solos. En árboles web,
`integrity.directories: false` deja fuera del inventario las entradas de directorio
y se siguen vigilando los archivos que contienen.

Los atributos extendidos y las ACL se guardan siempre y solo se comparan si el repositorio
lo pide con `integrity.xattrs: true` (incluye las capacidades de archivo que pone `setcap`
y las etiquetas de seguridad) e `integrity.acl: true`. Si el sistema de archivos de una
fuente no admite una comparación pedida, `doctor` lo advierte, y el daemon lo registra al
arrancar y deja un aviso en el estado del repositorio.

Si solo cambia la fecha de modificación (`mtime`) del mismo archivo, se genera un aviso
`T` cuando la nueva fecha queda **más de una hora** antes de la fecha de creación
(`btime`). Una hora exacta no basta. Si el sistema de archivos no proporciona la fecha
de creación, se omite esta comprobación. Si devuelve cero, corresponde al inicio de la
época Unix (1970-01-01 00:00 UTC).

Restaurar fechas sobre el mismo archivo con `touch -d` o `cp -p` puede activar esta regla.
También se aplica si `tar` o `rsync -a` restaura las fechas de directorios existentes,
salvo con `integrity.directories: false`. Si se sustituye el archivo conservando sus fechas
(`tar`, `rsync -a`, `unzip`), solo se registra un cambio cuando difiere otro campo comparado.
Los avisos e informes también señalan el desfase en otros cambios, incluidas las altas y bajas, si supera una hora.

`integrity.hash.algorithm` elige el hash, SHA256 por defecto. Con `on_event: true` el
hash de cada archivo se calcula al llegar sus eventos, y `full_scan_interval` o
`full_scan_schedule` recalculan el de todos los archivos de forma periódica. Cambiar el
algoritmo hace que cada archivo regular figure como cambio de contenido la siguiente vez
que se calcula su hash. `xxhash64` no es criptográfico: una colisión deliberada puede
ocultar un cambio de contenido.

El primer inventario de un repositorio es el punto de partida de las comparaciones
posteriores, así que revisa las fuentes antes de empezar a vigilarlas. El primer escaneo
de un catálogo vacío registra cada entrada como creada. Esto puede generar avisos de
cambios e informes y activar la inspección independiente de contenido sospechoso.

Para crear el inventario en silencio, detén el daemon y pon `notifications.use: []`,
`notifications.suspicious.use: []` y `reports.enabled: false` en ese repositorio.
Ejecuta `verify` y restaura los tres ajustes antes de volver a arrancar el daemon.
Si vacías `notifications.suspicious.use`, omites la inspección. Al reactivarla, los
archivos que sigan sin cambios quedarán sin revisar. Mantén los destinos activos si
quieres recibir los hallazgos del primer escaneo.

Con el daemon detenido, `verify` vuelve a escanear todas las fuentes, registra las
diferencias en el catálogo y encola sus avisos, que el daemon envía cuando vuelve a
ejecutarse. No hace commit en el mirror Git; lo hace la siguiente reconciliación del
daemon. Sale con 0 si no hay cambios, con 2 si ha registrado cambios (también en un
primer inventario) y con 1 si falla o si no encuentra cambios pero deja fuera archivos
que no paran de cambiar, que enumera en `unstable_paths`. Un fallo del runtime de Go
también sale con 2, así que los scripts deben comprobar además que imprimió su
resultado JSON:

```sh
sudo fsledger verify --repository system
```

### Avisos e informes

Los avisos inmediatos admiten correo y Slack, plantillas y agrupación de cambios.
Los avisos de cambios de un repositorio y destino comparten una ventana de entrega
(`notifications.batch_window`, que crece hasta `max_batch_window`). Con
`notifications.debounce: 5m` un aviso espera además a que pasen cinco minutos sin otro
cambio, pero nunca más de `max_batch_window` desde el primero. Un perfil de repositorio
puede fijar su propio `notifications.debounce`, o `0s` para desactivar el heredado.

El perfil también puede fijar cuánto tiempo agrupa fsledger los cambios de cada actor
antes de un commit. `commit.debounce` mide el tiempo sin cambios desde el evento más
reciente del grupo. La espera máxima, `commit.max_delay`, se cuenta desde el más antiguo.
Ambos plazos usan la hora de los eventos aunque los detectores los entreguen desordenados.
Por ejemplo, con `commit.debounce: 1s` y `commit.max_delay: 10s`, dos eventos separados
por 200 ms pueden confirmarse a los 1,2 segundos del primero. En la última décima parte
de `max_delay` bastan dos segundos sin cambios para evitar confirmar a medias un fichero
que se reescribe periódicamente. Una reconciliación programada espera a que se cierren
los grupos pendientes.

Los avisos e informes por correo llevan una firma con la versión de fsledger y la URL
del proyecto. Una sola línea en blanco separa el cuerpo de la firma aunque la plantilla
termine con varios saltos de línea LF o CRLF. Para agrupar avisos de cambios, fsledger
admite hasta 512 KiB entre el asunto y el cuerpo con la firma, antes de la codificación
MIME. Si una sola entrega supera ese límite, se envía por separado.

En Slack los mensajes van sin firma y se dividen por los saltos de línea siempre que se puede.
Cada envío admite hasta 12.000 caracteres después de escapar `&`, `<` y `>`. Si falla una
parte y el texto del mensaje sigue igual, el reintento empieza por la primera parte sin
confirmar.

Si un webhook de Slack devuelve HTTP 429, fsledger pausa los envíos a ese webhook
durante el plazo de `Retry-After`, hasta un máximo de 24 horas. El valor puede ser
una fecha HTTP futura o un número de segundos. Por ejemplo, `Retry-After: 300` pide
una pausa de cinco minutos. Si la espera habitual de la cola es mayor, se mantiene.

`notifications.ignore` filtra avisos de cambios por usuario, comando o ruta; no altera
el inventario ni los informes. `commit.defer` permite
aplazar commits de rutas o actores concretos hasta otro cambio no aplazado o un `flush`.
No tiene un plazo máximo y conserva la última versión observada pendiente entre reinicios.

`notifications.suspicious.use: [email-ops]` envía un aviso aparte cuando un fichero PHP, una
imagen, un `.htaccess`, un `.user.ini` o un `php.ini` nuevo o reescrito parece código
malicioso, aunque `notifications.ignore` silencie esa ruta. El aviso indica el motivo y,
cuando se conoce, el número de línea. Omite el contenido del fichero y se envía sin
esperar a `notifications.debounce`. fsledger lee el fichero al cerrar el grupo de cambios,
tras `commit.debounce` sin otro cambio o `commit.max_delay` como máximo. Si se borra antes,
se omite. Un aviso pide una revisión. Un fichero puede ser peligroso aunque ninguna regla
coincida. Usa `notifications.suspicious.ignore` para omitir ficheros ya revisados.

La inspección cubre ficheros de hasta 8 MiB inclusive. Si superan ese límite, los ficheros
PHP y de configuración generan un aviso de nivel bajo (`too-large`) y las imágenes se
omiten sin aviso. Las extensiones de imagen que se revisan son `.jpg`, `.jpeg`, `.png`,
`.gif`, `.ico`, `.bmp`, `.webp`, `.tif` y `.tiff`.

`notifications.ignore_known_files` permite silenciar altas y bajas de archivos regulares
con SHA256 y permisos conocidos. Cada regla requiere `paths`, `sha256` (64 dígitos
hexadecimales en minúsculas) y `mode`. Deben coincidir los tres.
Escribe los permisos en octal con un cero inicial. Por ejemplo, `fsledger check --effective`
muestra `0644` como `420` en decimal. Para un archivo sin permisos, usa `0000`. Si omites
`mode` o le asignas `null`, la configuración se rechaza.

Al menos un patrón de `paths` debe coincidir con la ruta completa del archivo. Por ejemplo,
`/srv/www/cache/*` selecciona solo los archivos del primer nivel de la caché. Usa
`/srv/www/cache/**` o `/srv/www/cache/` para incluir también los archivos de los
subdirectorios con el mismo hash y los mismos permisos.

Esta regla solo coincide con `/srv/www/cache/placeholder` si tiene los permisos
indicados y contiene únicamente `placeholder` seguido de un salto de línea. Si esa
ruta pasa a ser un directorio, los avisos de los archivos que contiene siguen activos.

```yaml
notifications:
  ignore_known_files:
    - paths: [/srv/www/cache/placeholder]
      sha256: 2f73349cfc4630255319c6c8dfc1b46a8996ace9d14d8e07563b165915918ec2
      mode: 0644
```

Las modificaciones de contenido, permisos y sustituciones de archivos existentes siguen
avisando, incluso al restaurar el contenido conocido. Los hashes desconocidos y otros
algoritmos no coinciden. El inventario y los informes conservan las observaciones.
Usa rutas concretas y contenido revisado para archivos generados, no para el código de
la aplicación.

Los informes tienen su propio calendario. Este fragmento puede añadirse al YAML principal
o a un perfil y requiere un notifier de correo `email-ops` configurado:

```yaml
reports:
  enabled: true
  format: summary
  schedule: "0 8 * * *"
  timezone: Europe/Madrid
  use: [email-ops]
  send_empty: false
```

`summary` reúne los totales del periodo y una muestra de rutas; `detailed` envía el
detalle dividido en partes acotadas. Los informes están desactivados por defecto.
Su diario es independiente de los avisos inmediatos y conserva la evidencia pendiente
ante reinicios o fallos de envío. Los huecos de observación se señalan como cobertura
incompleta. Sus recuentos representan observaciones, no commits ni archivos únicos.

Puedes preparar el transporte a partir de los ejemplos de [correo](examples/notifiers/email-ops.yaml)
y [Slack](examples/notifiers/slack-ops.yaml), y personalizar los avisos con las
[plantillas incluidas](examples/templates). El calendario del informe es independiente
del escaneo: elige los horarios según la duración real de tus recorridos.

### Publicación y sincronización con Git

Para publicar el historial de un repositorio Git, añade a su perfil:

```yaml
storage:
  git:
    remote: ssh://git@git.example/configuration.git
    branch: main
    push_interval: 1m
    push_timeout: 30s
```

`remote` admite una URL SSH o HTTPS, una ruta local absoluta o un nombre de remoto
de Git como `origin`. Una cadena vacía desactiva la publicación. Las URL SSH deben
incluir la ruta del repositorio. Antes de publicar, ejecuta `fsledger check` para
detectar si falta la ruta (`ssh://git@git.example`) o si has usado la sintaxis SCP
(`git@git.example:configuration.git`), que no se admite. Esta comprobación se hace
sin conectar con el servidor Git.

Configura las credenciales en SSH o, con HTTPS, en un asistente de credenciales de Git.
fsledger no lee `/etc/gitconfig` ni `~/.gitconfig`, así que configura los remotos por
nombre y los asistentes en el propio mirror. Por ejemplo, para fijar el asistente
del mirror `system`, ejecuta
`git -C /var/lib/fsledger/repos/system config credential.helper ASISTENTE`.

fsledger publica solo la rama indicada, sin force push, y reintenta los fallos de red
mientras sigue registrando cambios locales.

Asigna una rama propia a cada repositorio. En el mismo remoto pueden convivir
`app/web` y `app/log`. Git rechaza la combinación de `app` y `app/log` porque la
segunda empieza por el nombre completo de la primera seguido de `/`. `fsledger check`
detecta estos conflictos entre URL idénticas y entre rutas locales que, al resolver
los enlaces de confianza, apuntan al mismo destino. Si usas nombres de remotos,
comprueba su destino en cada mirror.

Si también quieres aplicar cambios procedentes de esa rama, activa
`storage.git.bidirectional: true`. Publica primero el historial local y trabaja sobre
un clon de esa misma historia. Se aceptan únicamente avances *fast-forward*; los cambios
locales pendientes tienen prioridad y los conflictos requieren resolución manual.

Esta opción permite modificar las fuentes con los permisos del daemon: utiliza una
rama de confianza y autoriza sus rutas escribibles en systemd. Las sustituciones son
atómicas por archivo, no para el árbol completo; una interrupción puede dejar cambios
parciales y no hay rollback automático. El diario permite recuperar trabajo pendiente
tras un reinicio. Los detalles están en [fsledger.yaml(5)](packaging/man/fsledger.yaml.5).

### Resúmenes con IA

Los perfiles de IA se cargan desde `ai/`, junto al YAML principal. Para añadir resúmenes
a los commits de un repositorio Git, selecciona un perfil existente y las rutas permitidas:

```yaml
ia_commit: [resumen]
ia_include: [/etc/ssh/sshd_config]
```

Admite OpenAI, Anthropic y endpoints compatibles con OpenAI. Las reglas de ocultación se
aplican a las rutas y al contenido antes de construir el diff que se envía al proveedor.
Los archivos `.env` y `wp-config.php`, y copias como `.env.local` o `wp-config.php.bak`,
no se envían nunca, aunque `ia_include` los seleccione. Cada perfil tiene un `timeout`
de 5 segundos por defecto y 20 como máximo. La preparación y todos los intentos
comparten un plazo igual al mayor de los tiempos configurados, con un mínimo de 5
segundos. Se rechaza la respuesta si el cuerpo HTTP supera los 64 KiB, aunque el resumen
sea breve. Si fallan todos los intentos, el commit conserva su mensaje habitual.

Ambos tipos de resumen están desactivados por defecto. Para resumir los informes
independientemente de los commits, usa `reports.ai` en un perfil Git o DB.
Este ejemplo requiere el notificador `email-ops` y el perfil de IA `resumen`.

```yaml
reports:
  enabled: true
  use: [email-ops]
  ai:
    enabled: true
    profiles: [resumen]
    include: [/etc/ssh/sshd_config]
```

Solo se envían los metadatos seleccionados, sin contenidos de archivos, valores de
atributos ni comandos de procesos. Para resumir cada parte de un informe se envían
hasta 32 observaciones. Tras aplicar las reglas de ocultación, los registros JSON y
los saltos de línea que los separan deben caber en el menor `max_diff_bytes` de los
perfiles seleccionados, con un máximo de 64 KiB. Consulta los ajustes de los perfiles
en [fsledger.yaml(5)](packaging/man/fsledger.yaml.5).

### Deduplicación

Un servicio aparte puede hacer que los archivos idénticos compartan sus bloques en btrfs,
o en XFS creado con `reflink=1`, como hace duperemove. Nunca cambia el contenido de los
archivos, pero sí cómo se almacenan las fuentes, y necesita poder escribir en ellas. Por
eso se ejecuta en un daemon propio, con su propia configuración,
[`/etc/fsledger/dedupe.yaml`](examples/dedupe.yaml), que solo admite repositorios
`type: dedupe` y necesita su propio `runtime` y su propio `storage.path`:

```yaml
# /etc/fsledger/dedupe/srv.yaml
type: dedupe
paths:
  - /srv
```

El daemon vuelve a escanear según su programación (`watch.backend: polling`) y, tras cada
escaneo, agrupa por tamaño y hash los archivos regulares de 128 KiB o más. El kernel
compara sus bytes antes de compartirlos, así que basta un hash rápido como `xxhash64`. Con
systemd, solo la unidad de deduplicación puede escribir en las fuentes:

```sh
sudo systemctl edit fsledger-dedupe   # [Service] ReadWritePaths=/srv
sudo systemctl enable --now fsledger-dedupe
```

La primera pasada lee todos los archivos. Para que no frene el resto del trabajo, añade al
mismo drop-in `CPUWeight=idle`, `IOReadBandwidthMax=/srv 50M`,
`IOWriteBandwidthMax=/var/lib/fsledger-dedupe 20M` y `MemoryHigh=1G`, que impide que su caché
de páginas desplace la de otros servicios. Los límites de ancho de banda se aplican a todo el
dispositivo que contiene cada ruta, aunque esté libre: a 50 MB/s, una primera pasada sobre
10 TB tarda más de dos días. Las prioridades de E/S no sirven: los discos NVMe suelen usar el
planificador `none`, que las ignora.

Excluye lo que nunca se puede escribir, como las instantáneas de btrfs de solo lectura y
los archivos inmutables: si no, fallan como errores en cada pasada. En XFS, un bloque
compartido necesita espacio nuevo al reescribirse, mientras que uno sin compartir se
reescribe en su sitio; con el sistema de archivos lleno, esa escritura falla. Por eso los
archivos no se comparten en un sistema de archivos con menos espacio libre que
`dedupe.min_free_percent`, el 10 % de su tamaño por defecto. btrfs escribe siempre cada
bloque en otro sitio, así que allí solo protege los archivos nodatacow.

`fsledger status -c /etc/fsledger/dedupe.yaml` muestra la última pasada en `dedupe`.
Si se detiene el servicio en plena pasada, `dedupe.result` indica `interrupted` incluso
cuando la falta de espacio impidió compartir bloques. Los bloques ya compartidos se conservan.

`fsledger dedupe -c /etc/fsledger/dedupe.yaml --repository srv` ejecuta una a demanda con
el servicio detenido. Una copia de trabajo de Git que comparte bloques con su fuente
conserva los bloques antiguos, así que deduplica árboles que ningún repositorio Git del
mismo sistema de archivos copie. Los detalles están en
[fsledger.yaml(5)](packaging/man/fsledger.yaml.5).

## Uso diario

Ejecuta `fsledger --help` para ver la lista de comandos en la salida estándar.
Si escribes `--help` después del comando, sus opciones se muestran por la salida
de error. Por ejemplo, `fsledger status --help` omite el selector de repositorio
porque el estado abarca todos los repositorios. Con `fsledger verify --help` puedes
consultar las opciones para verificar uno solo. Ambas formas funcionan sin leer
la configuración.

Ejecuta estos comandos con un usuario que pueda leer la configuración y acceder al estado
de los repositorios. En la instalación predeterminada solo root puede acceder a
`/etc/fsledger/fsledger.yaml`.

```sh
fsledger check --effective
fsledger check --recipients
fsledger doctor
fsledger status
fsledger flush --repository system
```

`check --effective` muestra la configuración resuelta y oculta los DSN de correo y las
URL de los webhooks. Después de cambiar una dirección, ejecuta `check --recipients` por
separado. Consulta a cada servidor de correo si acepta el remitente y los destinatarios
y cierra la sesión antes de enviar el mensaje. Los webhooks de Slack aparecen como
`not checked`.

Si el servidor rechaza alguna dirección y después se desconecta, el comando
conserva los rechazos con sus códigos SMTP, muestra `Check incomplete` y termina
con código 1. Puede haber destinatarios fuera de la lista para los que aún no
hubo respuesta. Repite la comprobación cuando el servidor esté disponible.

`status` reúne repositorios, detectores, escaneos, cambios pendientes y publicación Git.
`flush` solicita
de forma asíncrona procesar los cambios Git aplazados; consulta después `status` para
comprobar el resultado. Un repositorio que falla se reintenta automáticamente mientras los
demás siguen funcionando. Las opciones que un comando no usa, como `--repository` con
`status`, se rechazan. Añade `-c RUTA` a los comandos si usas otro archivo principal.

El daemon actualiza la hora de modificación de cada archivo de estado cada segundo.
Si se atrasa o adelanta más de cinco segundos respecto al reloj del sistema, `status`
avisa e indica `running=false`, y `fsledger_running` vale 0. Si la hora del archivo es
reciente, `status` conserva el valor de `running` registrado. Indica que el repositorio
está ocupado si el contenido tiene más de cinco segundos de antigüedad, como durante
una reconciliación larga. Si la fecha del contenido se adelanta más de cinco segundos,
aparece un aviso sobre esa fecha. En ese caso, comprueba el reloj del sistema.

Con el paquete `bash-completion`, el tabulador completa los comandos, sus opciones y los nombres
de los repositorios, que solo obtiene quien puede leer la configuración. Sin ese paquete, o con un
binario instalado a mano, añade `source <(fsledger completion bash)` a `~/.bashrc`.

Si pulsas el tabulador tras `fsledger check --r`, se completa `--recipients`.
Con `--effective` activo, fsledger deja de sugerir `--recipients` porque los dos
modos se ejecutan por separado. Con `--recipients` activo, deja de sugerir `--effective`.

Para completar nombres de repositorios de otra configuración, escribe `-c` y la ruta antes
de `--repository`. Con los perfiles de ejemplo, si pulsas el tabulador al final de
`fsledger dedupe -c /etc/fsledger/dedupe.yaml --repository s`, se completa `srv`.
Después del separador `--`, fsledger deja de sugerir opciones.

Para previsualizar un informe, detén el daemon y elige un repositorio cuyo catálogo
ya haya registrado un periodo de informes. El ejemplo `web-polling` activa los informes
y `system` los deja desactivados. La vista previa lee el catálogo sin avanzar el periodo,
llamar a la IA ni enviar correo.

```sh
fsledger report preview --repository web-polling
```

También con el daemon detenido, `outbox clear` descarta sin enviarlos todos los avisos
encolados de un repositorio, por ejemplo cuando su relay de correo no puede aceptarlos.
Los reintentos automáticos se detienen tras 32 intentos fallidos. Suelen tardar un día
y pueden alargarse si Slack pide pausas mayores. `status` advierte de que el aviso sigue
en cola. Al reiniciar el daemon se vuelve a intentar el envío si el notificador sigue
igual.
Si el servidor de correo rechaza definitivamente un destinatario, `status` lo advierte
desde el primer fallo. Los avisos agrupados en un mensaje de Slack parcialmente enviado
se reintentan juntos. Si uno agota sus reintentos, todo el grupo sigue en cola hasta el reinicio.
Los cambios registrados se conservan en el catálogo:

```sh
fsledger outbox clear --repository system
```

`restore` recupera una o varias rutas del último commit del mirror Git registrado hasta
el instante indicado, inclusive. El corte usa la fecha de registro del commit en Git
(`committer`). Si modificaste un archivo antes del corte pero el cambio se guardó en un
commit posterior, recuperarás la versión anterior, si existía.
Funciona con el daemon en marcha porque solo lee
objetos Git. Cada origen es una ruta del repositorio (`/etc/ssh` y `etc/ssh` son
equivalentes) y se restaura en su ubicación original, creando los directorios padre que falten.
Si una misma ruta aparece varias veces, se recupera una sola vez.
Para recuperar un único origen en otra ubicación, usa `--destination /ruta/absoluta`.
Una segunda ruta posicional es otro origen; la antigua sintaxis `ORIGEN DESTINO` pasa a ser
`ORIGEN --destination DESTINO`. La fecha admite
`AAAA-MM-DD`, `AAAA-MM-DD HH:MM[:SS]` en hora local o RFC 3339. En RFC 3339, usa dos
cifras para la hora, un punto para las fracciones de segundo y `Z` o un desplazamiento
como `+02:00`. Una fecha sin hora incluye
el último segundo del día en la zona horaria del servidor, incluso si el reloj cambia a
medianoche. Se rechazan las fechas y horas locales que el reloj se saltó. Si una hora se
repite, indica el desplazamiento respecto a UTC. En `Europe/Madrid`, por ejemplo,
`2026-10-25T02:30:00+02:00` selecciona la primera vez que el reloj marcó las 02:30 y
`2026-10-25T02:30:00+01:00` la segunda.

Para comprobar qué se restauraría a la primera de esas horas sin escribir en el destino,
ejecuta el comando con `--dry-run`.

```sh
sudo fsledger restore --repository system --date 2026-10-25T02:30:00+02:00 \
  --dry-run --destination /root/rescate/sshd_config /etc/ssh/sshd_config
```

Con `--overwrite off` (por defecto) no se tocan los archivos existentes.
`always` los sustituye conservando modo y propietario. `newer` solo sustituye un
archivo o enlace simbólico si el commit elegido es posterior a la fecha de modificación
del destino. Los archivos y enlaces restaurados toman la fecha del commit. Si repites
la restauración con `--overwrite newer` y esa fecha sigue intacta, aparece `skipped`
con el motivo `same modification time`. Solo se comparan las fechas. El contenido
puede ser distinto.

Nunca se siguen enlaces simbólicos: se rechaza un directorio
destino que sea un enlace o esté bajo uno, y fallan las entradas bajo un enlace o bajo un
directorio que falló. `--dry-run` muestra el plan sin escribir. Git no guarda más permisos
que el bit de ejecución: los archivos que no existían se crean con modo 0644 o 0755 y los
directorios con 0755, así que recupera los archivos privados, como las claves, en un directorio
al que solo entre root y ajusta su modo antes de devolverlos a su sitio. Tampoco se restauran
propietario, ACL ni atributos extendidos.

Consulta el resumen al terminar la restauración o la simulación. Con `--overwrite off`,
un archivo existente del mismo tipo cuenta como omitido (`skipped`). Un conflicto de
tipo, un origen ausente o un destino inaccesible cuentan como fallos (`failed`).
fsledger sigue con los demás orígenes y termina con código 1 si alguno falla.

Cada resultado ocupa una línea. Por ejemplo, en los nombres de archivo, un salto de
línea se muestra como `\n` y una barra invertida como `\\`, incluso en los mensajes
de fallo. Estas secuencias solo afectan a la salida. El nombre restaurado conserva
sus bytes originales.

```sh
sudo fsledger restore --repository system --date "2026-10-01 09:00" /etc/ssh --destination /root/rescate/ssh
sudo fsledger restore --repository system --date 2026-10-01 /etc/ssh/sshd_config /etc/hosts
sudo fsledger restore --repository system --date 2026-10-01 --overwrite always /etc/ssh/sshd_config
```

El servicio registra en stderr por defecto. Para guardar un log, configura
`logging.file` con una ruta absoluta; `logging.level` admite `debug`, `info`, `warning`
y `error`. La rotación es externa y requiere reiniciar para reabrir el archivo.
Los cambios de configuración también requieren reiniciar el servicio.

Los manuales instalados, `man fsledger`, `man fsledgerd` y `man 5 fsledger.yaml`, amplían
los comandos y opciones. También puedes consultar [fsledger(1)](packaging/man/fsledger.1)
y [fsledgerd(8)](packaging/man/fsledgerd.8) en el repositorio.

## Integración con otras herramientas

### Métricas

`fsledger metrics` escribe el estado de cada repositorio en el formato de texto de Prometheus,
por ejemplo para el colector textfile de node_exporter:

```sh
fsledger metrics > /var/lib/node_exporter/fsledger.prom.new &&
  mv /var/lib/node_exporter/fsledger.prom.new /var/lib/node_exporter/fsledger.prom
```

Lee las mismas instantáneas que `status`, así que necesita los mismos permisos, no escanea nada
y termina en 10 segundos como máximo. Todas las métricas menos `fsledger_build_info` llevan las
etiquetas `repository` y `type`, y ninguna nombra una ruta, un usuario ni un mensaje:

| Métrica | Significado |
| --- | --- |
| `fsledger_build_info` | Siempre 1; `version` es la de fsledger |
| `fsledger_running` | 1 mientras el daemon mantiene en marcha el repositorio |
| `fsledger_warnings` | Avisos que muestra `status` |
| `fsledger_last_reconciliation_timestamp_seconds` | Fin de la última reconciliación |
| `fsledger_last_full_scan_timestamp_seconds` | Fin del último escaneo que calculó todos los hashes |
| `fsledger_last_scan_duration_seconds` | Duración del último escaneo |
| `fsledger_entries` | Entradas del inventario |
| `fsledger_pending_events` | Eventos observados aún sin registrar |
| `fsledger_deferred_paths` | Rutas con el commit aplazado |
| `fsledger_unstable_paths` | Rutas omitidas porque no dejaban de cambiar |
| `fsledger_missing_sources`, `fsledger_skipped_sources` | Fuentes que no existen o no se pueden vigilar |
| `fsledger_unavailable_sources` | Fuentes cuyo sistema de archivos desapareció |
| `fsledger_unmounted_paths` | Puntos de montaje registrados sin nada montado |
| `fsledger_pending_notifications` | Notificaciones en la cola, incluidas las de las dos filas siguientes |
| `fsledger_exhausted_notifications` | Las que dejaron de reintentarse |
| `fsledger_rejected_notifications` | Las que tienen un destinatario que el servidor de correo rechaza |
| `fsledger_notification_overflows_total` | Notificaciones encoladas por encima de `notifications.max_pending` |
| `fsledger_last_published_timestamp_seconds` | Última publicación del historial Git |
| `fsledger_publish_failed` | 1 si falló la última publicación |

Un repositorio sin instantánea, porque el daemon está parado o aún no lo ha iniciado, solo tiene
`fsledger_running`, con el valor 0. Si la instantánea no se puede leer o su nombre de repositorio
o tipo difiere de la configuración, `metrics` omite ese repositorio y avisa por la salida de
error. El comando falla si no queda ningún repositorio. `status` falla en cuanto encuentra
una instantánea no válida.

### Servidor MCP

`fsledger mcp --client NOMBRE` responde a las preguntas de un cliente MCP, como un asistente de IA,
por la entrada y la salida estándar. No abre ningún puerto ni cambia nada. Los clientes están en
`mcp.yaml`, junto a la configuración principal, y no se atiende a nadie hasta que añades uno:

```yaml
# /etc/fsledger/mcp.yaml
clients:
  viewer: {access: read}
  maintainer: {access: backup}
```

| Herramienta | Nivel | Argumentos y respuesta |
| --- | --- | --- |
| `status` | `read` | `repository`, opcional: lo que muestra `fsledger status` |
| `check` | `read` | Si la configuración es válida, y las fuentes presentes, ausentes y omitidas |
| `history` | `read` | `repository`; opcionales `path`, `date` y `limit` (de 1 a 100, 20 por defecto) |
| `configuration` | `backup` | Lo que muestra `fsledger check --effective`, o por qué no es válida la configuración |

Los niveles son `read`, `backup`, `write` y `admin`, y cada uno incluye los anteriores. Como ninguna
herramienta cambia el sistema, `write` y `admin` dan lo mismo que `backup`. Cada herramienta publica su
nivel en `_meta`, en `io.github.inode64/access`. Se rechazan los clientes, niveles y argumentos
desconocidos, y `mcp.yaml` se vuelve a leer en cada llamada, así que quitar un cliente lo revoca al
momento.

`history` lista los commits de un repositorio Git, del más reciente al más antiguo, con el usuario y el
proceso que indicó Linux y hasta 50 rutas cambiadas por commit, sin el contenido de los archivos.
`changed` cuenta todas las rutas que cumplen el filtro opcional `path`, incluidas las que quedan fuera
de las primeras 50. `date` admite las formas de `restore --date` y selecciona los commits por
su fecha de registro en Git (`committer`) hasta ese momento, inclusive. Omite `date` para
consultar todas las fechas. Un instante anterior a `1970-01-01T00:00:00Z`
devuelve un error porque precede a cualquier commit de Git. Las respuestas son JSON.
Las listas de más de 100 elementos y los textos de más de 4 KiB se recortan, lo que
indica `truncated: true`, y una respuesta de más de 256 KiB se rechaza. Una llamada dura 30 segundos
como máximo.

Para consultar el último commit que modificó un archivo hasta el final de un día, pasa
estos argumentos a `history`. Si omites `limit`, recibirás hasta 20 commits. El valor cero
se rechaza.

```json
{"repository": "system", "path": "/etc/ssh/sshd_config", "date": "2026-09-05", "limit": 1}
```

Solo root puede leer el estado y la configuración, así que el servidor tiene que ejecutarse como root.
Para otra cuenta, autoriza en sudoers el comando completo con su cliente, o da a una clave SSH ese
comando y nada más:

```text
assistant ALL=(root) NOPASSWD: /usr/bin/fsledger mcp --client viewer
```

```text
restrict,command="/usr/bin/fsledger mcp --client viewer" ssh-ed25519 CLAVE_PUBLICA viewer
```

`make install` y los paquetes instalan `/usr/share/mcp-programs/fsledger.yml`, que indica a otros
programas cómo arrancar este servidor y leer las métricas. No nombra servidores, clientes ni niveles.

Los nombres de archivos, usuarios y procesos vienen del sistema vigilado y pueden contener texto escrito
para engañar a un asistente. Un cliente que usa un servicio en la nube le envía las respuestas.

## Protección de datos

- **Selecciona qué archivar antes de arrancar.** Un secreto que entre en Git puede
  permanecer en su historial aunque después lo excluyas. Las reglas de ocultación de IA
  protegen la entrada del proveedor; no cambian ni cifran los bytes archivados.
- **Separa contenido y metadatos.** Git guarda contenido, enlaces y el bit ejecutable;
  el catálogo registra atributos como propietario, permisos, ACL o
  xattrs. Git no conserva directorios vacíos ni todos esos metadatos en su árbol.
  Los nombres que Git rechaza incluso en Linux, como `git~1`, `.git.` o un enlace llamado
  `.gitmodules`, los demasiado largos para el sistema de archivos del mirror, normalmente de más
  de 255 bytes, y las rutas de 4096 bytes o más siguen en el catálogo pero no se copian al mirror.
- **Conserva las fuentes fuera del estado administrado.** No edites los mirrors mientras
  corre el daemon. Storage y runtime deben ser privados y se excluyen automáticamente
  de las fuentes de esa instancia. Las instancias independientes necesitan exclusiones compartidas.
  Los componentes `.git` y los nombres que empiezan por `.fsledger-inbound-` o `.fsledger-restore-`,
  los temporales que el propio fsledger crea en las fuentes, también se excluyen siempre; los
  cambios entrantes no pueden añadirlos.
- **Configura exclusiones para tus aplicaciones.** Admiten globs recursivos como `**` y
  se suman las reglas globales y las del repositorio. Excluir un directorio excluye también su
  contenido: la barra final, como en gitignore, se elimina y las barras repetidas se unen; los
  patrones con componentes `.` o `..` se rechazan porque nunca coinciden. Las alternativas pueden
  ser rutas absolutas, como en `{/srv/a,/srv/b}/cache`. Parte del
  [perfil de ejemplo](examples/excludes/common.yaml) y adapta cachés, temporales y secretos.
- **Protege el acceso al remoto.** Las restricciones de rama controlan quién escribe,
  no quién puede leer otras ramas. Utiliza repositorios privados separados cuando
  necesites separar el acceso a los datos.

Los enlaces simbólicos se conservan como enlaces y no se siguen durante la copia.
La atribución identifica lo que el sistema pudo observar: no garantiza identificar a
todos los procesos ni conservar cada versión intermedia de escrituras simultáneas.
La prioridad es guardar el estado observado sin inventar una identidad.

Las líneas de comandos se utilizan solo en memoria para los filtros locales `command_regex`.
Los commits, las evidencias del catálogo y las notificaciones registran el usuario, PID y
ejecutable disponibles, sin argumentos del proceso. Los fallos de Git indican el estado de
salida o la cancelación sin incluir argumentos ni salida de hooks en el estado, logs o avisos.

## Licencia

fsledger es software libre bajo **GPL-3.0-or-later**. Puedes redistribuirlo y modificarlo
bajo la versión 3 de la GNU General Public License o cualquier versión posterior.
Se distribuye sin garantía. Consulta [LICENSE](LICENSE).

[gitwatch]: https://github.com/gitwatch/gitwatch
[etckeeper]: https://etckeeper.branchable.com/
[aide]: https://aide.github.io/
[achiefs-fim]: https://github.com/Achiefs/fim
[wazuh-fim]: https://documentation.wazuh.com/current/user-manual/capabilities/file-integrity/index.html
[php2shell]: https://www.aikido.dev/blog/critical-vulnerabilities-in-php-php2shell
[php-security]: https://www.php.net/archive/2026.php
