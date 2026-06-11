#!/bin/bash
# cc-connect one-click install script
# Usage: curl -fsSL https://raw.githubusercontent.com/RuiqianZhang/cc-connect/feat/mimocode-agent/install.sh | bash

set -e

REPO="RuiqianZhang/cc-connect"
BINARY="cc-connect"

# Detect OS and architecture
detect_platform() {
    OS=$(uname -s | tr '[:upper:]' '[:lower:]')
    ARCH=$(uname -m)

    case "$OS" in
        linux)
            PLATFORM="linux"
            ;;
        darwin)
            PLATFORM="darwin"
            ;;
        *)
            echo "❌ Unsupported OS: $OS"
            exit 1
            ;;
    esac

    case "$ARCH" in
        x86_64|amd64)
            ARCH_NAME="amd64"
            ;;
        aarch64|arm64)
            ARCH_NAME="arm64"
            ;;
        *)
            echo "❌ Unsupported architecture: $ARCH"
            exit 1
            ;;
    esac

    BINARY_NAME="${BINARY}-${PLATFORM}-${ARCH_NAME}"
    if [ "$PLATFORM" = "windows" ] || [ -f "/c/" ] 2>/dev/null; then
        BINARY_NAME="${BINARY_NAME}.exe"
    fi
}

# Get latest release version
get_latest_version() {
    if command -v gh &> /dev/null; then
        VERSION=$(gh release list --repo "$REPO" --limit 1 --json tagName --jq '.[0].tagName' 2>/dev/null)
    fi
    
    if [ -z "$VERSION" ]; then
        VERSION=$(curl -fsSL "https://api.github.com/repos/${REPO}/releases/latest" | grep '"tag_name"' | head -1 | cut -d'"' -f4)
    fi

    if [ -z "$VERSION" ]; then
        echo "❌ Failed to get latest version"
        exit 1
    fi
    
    echo "📦 Latest version: $VERSION"
}

# Download binary
download_binary() {
    local download_url="https://github.com/${REPO}/releases/download/${VERSION}/${BINARY_NAME}"
    local install_dir="/usr/local/bin"
    
    echo "⬇️  Downloading ${BINARY_NAME}..."
    
    if command -v curl &> /dev/null; then
        curl -fsSL "$download_url" -o "/tmp/${BINARY_NAME}"
    elif command -v wget &> /dev/null; then
        wget -q "$download_url" -O "/tmp/${BINARY_NAME}"
    else
        echo "❌ Neither curl nor wget found"
        exit 1
    fi
    
    chmod +x "/tmp/${BINARY_NAME}"
    
    echo "📂 Installing to ${install_dir}/${BINARY}..."
    
    if [ -w "$install_dir" ]; then
        mv "/tmp/${BINARY_NAME}" "${install_dir}/${BINARY}"
    else
        sudo mv "/tmp/${BINARY_NAME}" "${install_dir}/${BINARY}"
    fi
}

# Verify installation
verify_installation() {
    if command -v "$BINARY" &> /dev/null; then
        echo ""
        echo "✅ Installation successful!"
        echo ""
        "$BINARY" --version
        echo ""
        echo "📖 Quick start:"
        echo "   $BINARY --help"
        echo "   $BINARY config init"
        echo ""
    else
        echo "❌ Installation failed. Please check your PATH."
        exit 1
    fi
}

# Main
main() {
    echo "🚀 Installing cc-connect..."
    echo ""
    
    detect_platform
    get_latest_version
    download_binary
    verify_installation
}

main "$@"
