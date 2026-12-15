#!/bin/sh
# AcessoFast — desinstalador do macOS.
#
# Uso (no Terminal):
#   sudo "/Library/Application Support/AcessoFast/desinstalar.sh"
#
# Tira o app, o agente e os tres servicos. NAO apaga o ID do computador (a config do cliente
# em ~/Library/Preferences e /var/root/Library/Preferences): reinstalando, o Mac volta com o
# mesmo ID e o painel reconhece o mesmo computador, sem cadastro duplicado. Igual ao Windows.

if [ "$(id -u)" != "0" ]; then
	echo "Rode com sudo:  sudo \"$0\""
	exit 1
fi

echo "Removendo o AcessoFast deste Mac..."

UID_CONSOLE="$(stat -f %u /dev/console 2>/dev/null || echo 0)"
if [ "$UID_CONSOLE" != "0" ]; then
	launchctl asuser "$UID_CONSOLE" launchctl bootout "gui/$UID_CONSOLE/com.carriez.AcessoFast_server" 2>/dev/null || true
fi
for LABEL in br.com.acessofast.agent com.carriez.AcessoFast_service; do
	launchctl bootout "system/$LABEL" 2>/dev/null || true
done

pkill -x AcessoFast 2>/dev/null || true
pkill -f "/Applications/AcessoFast.app/Contents/MacOS/service" 2>/dev/null || true
pkill -f "/Library/Application Support/AcessoFast/acessofast-agent" 2>/dev/null || true

rm -f /Library/LaunchDaemons/br.com.acessofast.agent.plist \
	/Library/LaunchDaemons/com.carriez.AcessoFast_service.plist \
	/Library/LaunchAgents/com.carriez.AcessoFast_server.plist
rm -rf /Applications/AcessoFast.app \
	/Library/Logs/AcessoFast \
	"/Library/Application Support/AcessoFast-marca" \
	"/Library/Application Support/AcessoFast-pacote"
pkgutil --forget br.com.acessofast.installer >/dev/null 2>&1 || true

# Por ultimo: e a pasta onde este proprio script mora (e o token do agente).
rm -rf "/Library/Application Support/AcessoFast"

echo "AcessoFast removido."
exit 0
