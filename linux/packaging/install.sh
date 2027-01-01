#!/usr/bin/env bash
set -euo pipefail

SRC_DIR="$(cd "$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")" && pwd)"
MODE="auto"
INSTALL_DEPS=1

while [ $# -gt 0 ]; do
  case "$1" in
    --system)
      MODE="system"
      ;;
    --user)
      MODE="user"
      ;;
    --no-deps)
      INSTALL_DEPS=0
      ;;
    -h|--help)
      echo "Usage: ./install.sh [--user | --system] [--no-deps]"
      echo "  --user     Install to ~/.local (default for non-root users)"
      echo "  --system   Install to /opt/zhaohua-ai and /usr/local/bin/zhaohua-ai (default for root)"
      echo "  --no-deps  Skip GTK 3 runtime dependency installation"
      exit 0
      ;;
    *)
      echo "Unknown option: $1" >&2
      exit 1
      ;;
  esac
  shift
done

if [ "$MODE" = "auto" ]; then
  if [ "$(id -u)" -eq 0 ]; then
    MODE="system"
  else
    MODE="user"
  fi
fi

SUDO=""
if [ "$MODE" = "system" ]; then
  INSTALL_DIR="/opt/zhaohua-ai"
  BIN_LINK="/usr/local/bin/zhaohua-ai"
  DESKTOP_DIR="/usr/share/applications"
  ICON_ROOT="/usr/share/icons/hicolor"
  ICON_DIR="${ICON_ROOT}/256x256/apps"
  if [ "$(id -u)" -ne 0 ]; then
    if command -v sudo >/dev/null 2>&1; then
      SUDO="sudo"
    else
      echo "Error: --system requires root privileges or sudo." >&2
      exit 1
    fi
  fi
else
  INSTALL_DIR="${HOME}/.local/share/zhaohua-ai"
  BIN_LINK="${HOME}/.local/bin/zhaohua-ai"
  DESKTOP_DIR="${HOME}/.local/share/applications"
  ICON_ROOT="${HOME}/.local/share/icons/hicolor"
  ICON_DIR="${ICON_ROOT}/256x256/apps"
fi

check_gtk3() {
  local ldconfig_bin="ldconfig"
  if ! command -v ldconfig >/dev/null 2>&1 && [ -x /sbin/ldconfig ]; then
    ldconfig_bin="/sbin/ldconfig"
  fi
  if command -v "$ldconfig_bin" >/dev/null 2>&1 || [ -x "$ldconfig_bin" ]; then
    "$ldconfig_bin" -p 2>/dev/null | grep -q 'libgtk-3\.so\.0'
    return $?
  fi
  return 0
}

offer_gtk3_install() {
  local pkg_cmd=""
  local pkg_args=()
  if command -v apt-get >/dev/null 2>&1; then
    pkg_cmd="apt-get"
    pkg_args=(install -y libgtk-3-0)
  elif command -v dnf >/dev/null 2>&1; then
    pkg_cmd="dnf"
    pkg_args=(install -y gtk3)
  elif command -v pacman >/dev/null 2>&1; then
    pkg_cmd="pacman"
    pkg_args=(-Sy --noconfirm gtk3)
  elif command -v zypper >/dev/null 2>&1; then
    pkg_cmd="zypper"
    pkg_args=(install -y libgtk-3-0)
  fi

  if [ -z "$pkg_cmd" ]; then
    echo "Warning: libgtk-3.so.0 was not found. Please install GTK 3 via your package manager." >&2
    return 0
  fi

  local pm_sudo=""
  if [ "$(id -u)" -ne 0 ]; then
    if command -v sudo >/dev/null 2>&1; then
      pm_sudo="sudo"
    else
      echo "Warning: libgtk-3.so.0 is missing. Install it as root with: $pkg_cmd ${pkg_args[*]}" >&2
      return 0
    fi
  fi

  local do_install=0
  if [ "$(id -u)" -eq 0 ]; then
    do_install=1
  elif [ -t 0 ]; then
    read -r -p "libgtk-3.so.0 is missing. Install GTK 3 using ${pkg_cmd}? [Y/n] " reply
    case "${reply:-Y}" in
      [Yy]*) do_install=1 ;;
      *) do_install=0 ;;
    esac
  else
    echo "Warning: libgtk-3.so.0 is missing. Run: ${pm_sudo:+$pm_sudo }$pkg_cmd ${pkg_args[*]}" >&2
    return 0
  fi

  if [ "$do_install" -eq 1 ]; then
    if [ "$pkg_cmd" = "apt-get" ]; then
      ${pm_sudo:+$pm_sudo} apt-get update
      ${pm_sudo:+$pm_sudo} apt-get install -y libgtk-3-0 || ${pm_sudo:+$pm_sudo} apt-get install -y libgtk-3-0t64
    else
      ${pm_sudo:+$pm_sudo} "$pkg_cmd" "${pkg_args[@]}"
    fi
  fi
}

for required in "bundle/zhaohua-ai" "zhaohua-ai" "zhaohua-ai.desktop" "zhaohua-ai.png"; do
  if [ ! -e "${SRC_DIR}/${required}" ]; then
    echo "Error: missing required package file: ${SRC_DIR}/${required}" >&2
    exit 1
  fi
done

if [ "$INSTALL_DEPS" -eq 1 ] && ! check_gtk3; then
  offer_gtk3_install
fi

${SUDO:+$SUDO} mkdir -p "$INSTALL_DIR" "$(dirname "$BIN_LINK")" "$DESKTOP_DIR" "$ICON_DIR"
${SUDO:+$SUDO} rm -rf "${INSTALL_DIR}/bundle"
${SUDO:+$SUDO} cp -a "${SRC_DIR}/bundle" "${INSTALL_DIR}/bundle"
${SUDO:+$SUDO} cp "${SRC_DIR}/zhaohua-ai" "${INSTALL_DIR}/zhaohua-ai"
${SUDO:+$SUDO} chmod 0755 "${INSTALL_DIR}/zhaohua-ai" "${INSTALL_DIR}/bundle/zhaohua-ai"
if [ -f "${SRC_DIR}/uninstall.sh" ]; then
  ${SUDO:+$SUDO} cp "${SRC_DIR}/uninstall.sh" "${INSTALL_DIR}/uninstall.sh"
  ${SUDO:+$SUDO} chmod 0755 "${INSTALL_DIR}/uninstall.sh"
fi
${SUDO:+$SUDO} cp "${SRC_DIR}/zhaohua-ai.png" "${ICON_DIR}/zhaohua-ai.png"
${SUDO:+$SUDO} chmod 0644 "${ICON_DIR}/zhaohua-ai.png"
${SUDO:+$SUDO} ln -sf "${INSTALL_DIR}/zhaohua-ai" "$BIN_LINK"

DESKTOP_FILE="${DESKTOP_DIR}/zhaohua-ai.desktop"
DESKTOP_CONTENT="[Desktop Entry]
Type=Application
Version=1.0
Name=ZhaoHua AI
Comment=ZhaoHua AI Chat & Remote Work Client
Exec=${INSTALL_DIR}/zhaohua-ai %U
Icon=${ICON_DIR}/zhaohua-ai.png
Terminal=false
Categories=Utility;Development;Network;
StartupWMClass=fun.zhaohua.chat
Actions=x11-mode;

[Desktop Action x11-mode]
Name=Launch in X11 Compatibility Mode
Name[zh_CN]=以 X11 兼容模式启动
Exec=${INSTALL_DIR}/zhaohua-ai --x11 %U"

if [ -n "$SUDO" ]; then
  printf '%s\n' "$DESKTOP_CONTENT" | $SUDO tee "$DESKTOP_FILE" >/dev/null
  $SUDO chmod 0644 "$DESKTOP_FILE"
else
  printf '%s\n' "$DESKTOP_CONTENT" > "$DESKTOP_FILE"
  chmod 0644 "$DESKTOP_FILE"
fi

if command -v update-desktop-database >/dev/null 2>&1; then
  ${SUDO:+$SUDO} update-desktop-database "$DESKTOP_DIR" >/dev/null 2>&1 || true
fi
if command -v gtk-update-icon-cache >/dev/null 2>&1; then
  ${SUDO:+$SUDO} gtk-update-icon-cache -f -t "$ICON_ROOT" >/dev/null 2>&1 || true
fi

echo "ZhaoHua AI Desktop installed successfully (${MODE} mode):"
echo "  App bundle : ${INSTALL_DIR}"
echo "  Launcher   : ${BIN_LINK}"
echo "  Desktop    : ${DESKTOP_FILE}"
echo "  Icon       : ${ICON_DIR}/zhaohua-ai.png"
if [ "$MODE" = "user" ]; then
  case ":${PATH:-}:" in
    *":${HOME}/.local/bin:"*) ;;
    *) echo "Note: add \$HOME/.local/bin to your PATH to launch 'zhaohua-ai' from any terminal." ;;
  esac
fi
