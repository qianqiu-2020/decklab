"""Locate the native executable installed with this copy of DeckLab."""
import os
from pathlib import Path
import sys


def installation_root():
    if getattr(sys, 'frozen', False):
        return Path(sys.executable).parent
    return Path(__file__).resolve().parents[1]


def bundled_gateway(root=None):
    root = root if root is not None else Path(__file__).resolve().parents[1]
    roots = [Path(sys.executable).parent, root] if getattr(sys, 'frozen', False) else [root]
    for directory in roots:
        candidate = directory / ('decklab-mcp-gateway.exe' if os.name == 'nt' else 'decklab-mcp-gateway')
        if os.path.lexists(candidate):
            if not candidate.is_file() or not os.access(candidate, os.X_OK):
                raise RuntimeError('内置 MCP 网关不可执行，请检查安装包和文件权限')
            return candidate
    return None
