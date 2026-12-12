"""Build missing replay maps from a local War Thunder installation."""

from concurrent.futures import ThreadPoolExecutor
from hashlib import sha256
from io import BytesIO
import logging
import os
from pathlib import Path
import platform
import re
import subprocess
import sys
from tempfile import TemporaryDirectory
from threading import Lock
from time import monotonic
from urllib.request import urlopen
from zipfile import BadZipFile, ZipFile

from scripts.extract_flight_terrain import export_level, map_export_task, map_image_path


LOGGER = logging.getLogger(__name__)
RETRY_SECONDS = 300
TOOLS = {
    "ooz": (
        "WTSTAT_OOZ", "https://github.com/powzix/ooz/releases/download/v7.0/ooz-7.0.zip",
        "b39fdb41848970ec9e471677817f5d49fe0222472b103dcf92c4babb3a0c50c6", "64bit/ooz.exe",
    ),
    "wt-unpack": (
        "WTSTAT_WT_UNPACK", "https://github.com/patodois/wt-unpack/releases/download/v0.5.1/wt-unpack-v0.5.1-windows-x86_64.zip",
        "7b67c80c3fb332efc93cdacdb37da7e3752580dcb1a72f62d1ad1d6e446f893b",
        "wt-unpack-v0.5.1-windows-x86_64/wt-unpack.exe",
    ),
}


def building_cache_path(cache, name):
    return cache / f"{name}.buildings-v2.json"


def steam_libraries():
    home = Path.home()
    steam_dirs = [home / ".steam/steam", home / ".local/share/Steam", home / "Library/Application Support/Steam"]
    if sys.platform == "win32":
        import winreg

        for key in ("ProgramFiles(x86)", "ProgramFiles"):
            if parent := os.environ.get(key):
                steam_dirs.append(Path(parent) / "Steam")
        try:
            with winreg.OpenKey(winreg.HKEY_CURRENT_USER, r"Software\Valve\Steam") as key:
                steam_dirs.insert(0, Path(winreg.QueryValueEx(key, "SteamPath")[0]))
        except OSError:
            pass
    for steam in steam_dirs:
        yield steam
        try:
            folders = (steam / "steamapps/libraryfolders.vdf").read_text(encoding="utf-8-sig")
        except (OSError, UnicodeError):
            continue
        for library in re.findall(r'"path"\s+"([^"\r\n]+)"', folders):
            yield Path(library.replace("\\\\", "\\"))


def locate_war_thunder(root):
    if config := os.environ.get("WTSTAT_GAME_DIR"):
        game = Path(config).expanduser()
        return game if (game / "levels").is_dir() else None
    candidates = [root.parent / "WarThunder", root.parent / "War Thunder"]
    if sys.platform == "win32":
        candidates.append(Path("C:/Games/WarThunder"))
        for variable in ("ProgramFiles(x86)", "ProgramFiles", "LOCALAPPDATA"):
            if parent := os.environ.get(variable):
                candidates.append(Path(parent) / "WarThunder")
    candidates.extend(library / "steamapps/common/War Thunder" for library in steam_libraries())
    return next((game for game in candidates if (game / "levels").is_dir()), None)


class FlightMapCache:
    def __init__(self):
        self.worker = ThreadPoolExecutor(max_workers=1, thread_name_prefix="flight-map")
        self.lock = Lock()
        self.jobs = {}
        self.tool_failed_at = {}

    def generating(self, name, catalog, root, cache):
        tool = root / "bin" / "wtstat_ground_buildings.exe"
        need_buildings = name.startswith("avg_") and name.endswith("_tankmap") and tool.is_file()
        if (map_image_path(cache, name).is_file() and (cache / f"{name}.wth").is_file()
                and (not need_buildings or building_cache_path(cache, name).is_file())):
            return False
        with self.lock:
            key = cache, name
            if previous := self.jobs.get(key):
                if not previous.done():
                    return True
                if monotonic() - previous.result() < RETRY_SECONDS:
                    return False
            game = locate_war_thunder(root)
            if game is None:
                return False
            level = game / "levels" / f"{name.removesuffix('_tankmap')}.bin"
            if not level.is_file():
                return False
            self.jobs[key] = self.worker.submit(self.build, level, name, catalog, root, cache)
            return True

    def build(self, level, name, catalog, root, cache):
        try:
            cache.mkdir(parents=True, exist_ok=True)
            needs_height = not (cache / f"{name}.wth").is_file()
            if needs_height or not map_image_path(cache, name).is_file():
                decoder = self.tool("ooz", cache.parent / "map_tools")
                unpack = self.tool("wt-unpack", cache.parent / "map_tools") if needs_height else None
                for result in export_level(map_export_task(level, name, catalog, root, cache, decoder, unpack)):
                    LOGGER.info("%s", result)
        except Exception:
            LOGGER.exception("Could not generate map %s", name)
        if name.startswith("avg_") and name.endswith("_tankmap"):
            try:
                self.build_buildings(level, name, catalog["maps"][name], root, cache)
            except (OSError, subprocess.SubprocessError):
                LOGGER.exception("Could not read building placements for %s", name)
        return monotonic()

    @staticmethod
    def build_buildings(level, name, bounds, root, cache):
        executable = root / "bin" / "wtstat_ground_buildings.exe"
        destination = building_cache_path(cache, name)
        if not executable.is_file() or destination.is_file():
            return
        with TemporaryDirectory(dir=cache) as scratch:
            temporary = Path(scratch) / destination.name
            subprocess.run([str(executable), str(level.parent.parent), str(level), str(temporary),
                            *map(str, bounds)], check=True, timeout=90, capture_output=True,
                           creationflags=getattr(subprocess, "CREATE_NO_WINDOW", 0))
            temporary.replace(destination)

    def tool(self, name, storage):
        variable, url, checksum, member = TOOLS[name]
        if override := os.environ.get(variable):
            executable = Path(override).expanduser().resolve()
            return executable if executable.is_file() else None
        if sys.platform != "win32" or platform.machine().lower() not in ("amd64", "x86_64"):
            return None
        executable = storage / f"{name}-{checksum[:12]}.exe"
        if executable.is_file():
            return executable
        key = storage, name
        if key in self.tool_failed_at and monotonic() - self.tool_failed_at[key] < RETRY_SECONDS:
            return None
        try:
            size_limit = 5 * 1024 * 1024
            with urlopen(url, timeout=15) as response:
                archive = response.read(size_limit + 1)
            if len(archive) > size_limit or sha256(archive).hexdigest() != checksum:
                raise ValueError("unexpected decoder archive checksum")
            with ZipFile(BytesIO(archive)) as assets:
                binary = assets.read(member)
            storage.mkdir(parents=True, exist_ok=True)
            with TemporaryDirectory(dir=storage) as scratch:
                temporary = Path(scratch) / executable.name
                temporary.write_bytes(binary)
                temporary.replace(executable)
            return executable
        except (OSError, ValueError, BadZipFile, KeyError) as error:
            self.tool_failed_at[key] = monotonic()
            LOGGER.warning("Could not prepare %s: %s", name, error)
            return None
