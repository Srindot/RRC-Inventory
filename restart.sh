#!/bin/bash

# Restart Script for RRC Inventory Management System
#
# Pass --build to pick up new code after a git pull.
#
# This deliberately does not call stop.sh: stopping is treated as "take the
# service down and keep it down", so it disables the boot autostart. A restart
# should leave that setting exactly as it found it.

source "$(dirname "$0")/compose-cmd.sh"

REBUILD=false
if [ "$1" = "--build" ] || [ "$1" = "-b" ]; then
    REBUILD=true
fi

echo "🔄 Restarting RRC Inventory..."

warn_env_permissions

# Build before taking anything down, so a failed build (no network, a broken
# commit) leaves the running site alone.
if [ "$REBUILD" = true ]; then
    echo "🔨 Rebuilding images from the current source (the site stays up)..."
    if ! $DOCKER_COMPOSE_CMD build; then
        echo "❌ Build failed - the site is still running the previous version"
        exit 1
    fi
fi

# down removes the containers, which also avoids docker-compose v1's
# ContainerConfig error when recreating from a fresh image.
$DOCKER_COMPOSE_CMD down

if ! compose_recreate false; then
    echo "❌ Failed to restart RRC Inventory"
    exit 1
fi

echo ""
echo "✅ RRC Inventory restarted successfully!"
echo ""
echo "   🖥️  Local:        http://localhost"
echo "   📱 Network (IP):   http://$(hostname -I | awk '{print $1}')"
echo ""
echo "📊 To view logs: ./logs.sh"
echo "📈 To check status: ./status.sh"

if [ "$REBUILD" = false ]; then
    echo ""
    echo "ℹ️  Restarted from the existing images. After a git pull run: ./restart.sh --build"
fi
