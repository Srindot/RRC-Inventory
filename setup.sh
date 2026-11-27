#!/bin/bash

# RRC Inventory Management System - Setup Script
# This script builds and sets up the Docker environment

set -e  # Exit on any error

echo "🚀 Setting up RRC Inventory Management System..."
echo "================================================"

# Color codes for output
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
BLUE='\033[0;34m'
NC='\033[0m' # No Color

# Function to print colored output
print_status() {
    echo -e "${BLUE}[INFO]${NC} $1"
}

print_success() {
    echo -e "${GREEN}[SUCCESS]${NC} $1"
}

print_warning() {
    echo -e "${YELLOW}[WARNING]${NC} $1"
}

print_error() {
    echo -e "${RED}[ERROR]${NC} $1"
}

# Check if Docker is installed
print_status "Checking Docker installation..."
if ! command -v docker &> /dev/null; then
    print_error "Docker is not installed. Please install Docker first."
    exit 1
fi

# Check if Docker Compose is installed (support both v1 and v2)
print_status "Checking Docker Compose installation..."
if docker compose version &> /dev/null; then
    COMPOSE_CMD="docker compose"
elif docker-compose --version &> /dev/null; then
    COMPOSE_CMD="docker-compose"
else
    print_error "Docker Compose is not installed. Please install Docker Compose first."
    exit 1
fi

print_success "Docker and Docker Compose are installed."

# Check Docker permissions
print_status "Checking Docker permissions..."
if ! docker ps &> /dev/null; then
    print_warning "Docker permission issue detected. Trying to fix..."
    if groups $USER | grep -q docker; then
        print_status "User is in docker group, but session needs refresh."
        print_status "Using sudo for Docker commands..."
        DOCKER_CMD="sudo docker"
        if [[ "$COMPOSE_CMD" == "docker compose" ]]; then
            DOCKER_COMPOSE_CMD="sudo docker compose"
        else
            DOCKER_COMPOSE_CMD="sudo docker-compose"
        fi
    else
        print_error "User is not in docker group. Please run: sudo usermod -aG docker \$USER"
        print_error "Then log out and log back in, or restart your system."
        exit 1
    fi
else
    print_success "Docker permissions are correct."
    DOCKER_CMD="docker"
    DOCKER_COMPOSE_CMD="$COMPOSE_CMD"
fi

# Stop any running containers
print_status "Stopping any existing containers..."
$DOCKER_COMPOSE_CMD down 2>/dev/null || true

# Clean up dangling images left by earlier builds. Never prune volumes here:
# the database and every item photo live in named volumes, and
# "system prune --volumes" deletes them once the containers are down.
print_status "Cleaning up dangling Docker images..."
$DOCKER_CMD image prune -f 2>/dev/null || true

# Build all services
print_status "Building Docker images..."
print_status "This may take a few minutes on first run..."

if $DOCKER_COMPOSE_CMD build --no-cache; then
    print_success "Docker images built successfully!"
else
    print_error "Failed to build Docker images."
    exit 1
fi

# Create necessary directories
print_status "Creating necessary directories..."
mkdir -p backend/uploads 2>/dev/null || true

# Set proper permissions
print_status "Setting up permissions..."
chmod +x start.sh 2>/dev/null || true
chmod +x restart.sh 2>/dev/null || true
chmod +x stop.sh 2>/dev/null || true
chmod +x logs.sh 2>/dev/null || true
chmod +x status.sh 2>/dev/null || true
chmod +x compose-cmd.sh 2>/dev/null || true
# .env holds the printer access codes and the database password; on a shared
# server any other account could read them and drive the printers directly.
if [ -f .env ]; then
    chmod 600 .env && print_success ".env is readable only by $(id -un)"
fi

print_success "Setup completed successfully!"

# Setup auto-start on system reboot
print_status "Setting up auto-start on system reboot..."
SERVICE_FILE="/etc/systemd/system/rrc-inventory.service"

# The unit in the repo carries the paths of whoever committed it. Rewrite them
# for this machine, or the service silently fails to start on every boot for
# anyone who cloned somewhere else or under a different account.
REPO_DIR="$(cd "$(dirname "$0")" && pwd)"

# render_service writes the unit with this machine's paths filled in. The unit
# in the repo uses @REPO_DIR@ / @USER@ / @GROUP@ placeholders; the line-anchored
# rewrites also cover units installed from older copies with real paths in them.
render_service() {
    sed -e "s|@REPO_DIR@|${REPO_DIR}|g" \
        -e "s|@USER@|${USER}|g" \
        -e "s|@GROUP@|$(id -gn)|g" \
        -e "s|^WorkingDirectory=.*|WorkingDirectory=${REPO_DIR}|" \
        -e "s|^ExecStart=.*|ExecStart=${REPO_DIR}/start.sh|" \
        -e "s|^ExecStop=.*|ExecStop=${REPO_DIR}/stop.sh --no-disable|" \
        -e "s|^User=.*|User=${USER}|" \
        -e "s|^Group=.*|Group=$(id -gn)|" \
        rrc-inventory.service
}

if render_service | sudo tee "$SERVICE_FILE" > /dev/null 2>&1; then
    sudo systemctl daemon-reload
    sudo systemctl enable rrc-inventory.service
    print_success "Auto-start configured for ${REPO_DIR} as ${USER}."
else
    # Kept out of the repo so the rendered copy never ends up in a commit.
    RENDERED_SERVICE="$(mktemp "${TMPDIR:-/tmp}/rrc-inventory.service.XXXXXX")"
    render_service > "$RENDERED_SERVICE"
    print_warning "Could not set up auto-start. You can set it up manually later with:"
    print_warning "  sudo cp ${RENDERED_SERVICE} ${SERVICE_FILE}"
    print_warning "  sudo systemctl daemon-reload"
    print_warning "  sudo systemctl enable rrc-inventory.service"
fi

# Nightly backups. Off unless asked for: it edits this user's crontab.
BACKUP_LINE="30 2 * * * ${REPO_DIR}/backup.sh --cron >> ${REPO_DIR}/backups/backup.log 2>&1"
if crontab -l 2>/dev/null | grep -qF "${REPO_DIR}/backup.sh"; then
    print_success "Nightly backups are already in the crontab."
elif [ -t 0 ]; then
    read -r -p "Back up every night at 02:30 (adds a line to ${USER}'s crontab)? [y/N] " ADD_CRON
    if [[ "$ADD_CRON" =~ ^[Yy] ]]; then
        mkdir -p "${REPO_DIR}/backups" && chmod 700 "${REPO_DIR}/backups"
        if ( crontab -l 2>/dev/null; echo "$BACKUP_LINE" ) | crontab -; then
            print_success "Nightly backups added. Copy archives off this machine regularly."
        else
            print_warning "Could not edit the crontab. Add this line with crontab -e:"
            print_warning "  $BACKUP_LINE"
        fi
    else
        print_warning "No nightly backups. To add them later: crontab -e, then"
        print_warning "  $BACKUP_LINE"
    fi
fi

# Note: mDNS/Bonjour support removed. Use server IP to access the application.
print_status "Using IP-based access instructions. mDNS setup removed."

echo ""
echo "================================================"
echo -e "${GREEN}🎉 RRC Inventory System is ready!${NC}"
echo ""
echo "System Management:"
echo -e "  📦 Start system:     ${BLUE}./start.sh${NC}"
echo -e "  🛑 Stop system:      ${BLUE}./stop.sh${NC}"
echo -e "  📊 View logs:        ${BLUE}./logs.sh${NC}"
echo -e "  🔄 Auto-start:       ${GREEN}✅ Enabled${NC} (starts on reboot)"
echo ""
echo "Access URLs:"
echo -e "  🌐 Local:            ${BLUE}http://localhost${NC}"
echo -e "  📱 Network (IP):     ${BLUE}http://$(hostname -I | awk '{print $1}')${NC}"
echo ""
echo "Admin Credentials:"
echo -e "  👤 Set in ${BLUE}.env${NC} (ADMIN_USERNAME / ADMIN_PASSWORD)"
echo -e "  🔑 If ADMIN_PASSWORD was empty, a random one is printed in ${BLUE}./logs.sh${NC}"
echo ""
echo -e "${YELLOW}📡 Network Note:${NC} Make sure you're connected to wifi@iiith or using OpenVPN"
echo "================================================"