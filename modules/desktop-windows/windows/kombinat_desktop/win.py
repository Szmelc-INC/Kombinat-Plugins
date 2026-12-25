"""The few Windows calls the libraries do not cover: the widget's window, the cursor, one running copy, WSL."""
from __future__ import annotations

import ctypes
import os
import subprocess
from ctypes import wintypes

from .core import NO_WINDOW

user32 = ctypes.WinDLL("user32", use_last_error=True)
kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
shell32 = ctypes.WinDLL("shell32")

EXSTYLE = -20
TOPMOST, CLICK_THROUGH, TOOL, IN_TASKBAR, LAYERED, NO_FOCUS = 0x8, 0x20, 0x80, 0x40000, 0x80000, 0x8000000
CTRL, LEFT_BUTTON, ALT = 0x11, 0x01, 0x12
Rect = tuple[int, int, int, int]


class MonitorInfo(ctypes.Structure):
    _fields_ = [("size", wintypes.DWORD), ("whole", wintypes.RECT), ("work", wintypes.RECT), ("flags", wintypes.DWORD)]


for name, result, arguments in (
    ("GetWindowLongPtrW", ctypes.c_ssize_t, [wintypes.HWND, ctypes.c_int]),
    ("SetWindowLongPtrW", ctypes.c_ssize_t, [wintypes.HWND, ctypes.c_int, ctypes.c_ssize_t]),
    ("SetWindowPos", wintypes.BOOL, [wintypes.HWND, wintypes.HWND, *[ctypes.c_int] * 4, wintypes.UINT]),
    ("SetLayeredWindowAttributes", wintypes.BOOL, [wintypes.HWND, wintypes.COLORREF, wintypes.BYTE, wintypes.DWORD]),
    ("GetWindowRect", wintypes.BOOL, [wintypes.HWND, ctypes.POINTER(wintypes.RECT)]),
    ("ShowWindow", wintypes.BOOL, [wintypes.HWND, ctypes.c_int]),
    ("IsIconic", wintypes.BOOL, [wintypes.HWND]),
    ("SetForegroundWindow", wintypes.BOOL, [wintypes.HWND]),
    ("GetDpiForWindow", wintypes.UINT, [wintypes.HWND]),
    ("GetAsyncKeyState", ctypes.c_short, [ctypes.c_int]),
    ("MonitorFromRect", wintypes.HMONITOR, [ctypes.POINTER(wintypes.RECT), wintypes.DWORD]),
    ("GetMonitorInfoW", wintypes.BOOL, [wintypes.HMONITOR, ctypes.POINTER(MonitorInfo)]),
):
    getattr(user32, name).restype = result
    getattr(user32, name).argtypes = arguments
class JobLimits(ctypes.Structure):
    """JOBOBJECT_EXTENDED_LIMIT_INFORMATION; only the flags are used."""
    _fields_ = [("times", ctypes.c_int64 * 2), ("flags", wintypes.DWORD), ("sizes", ctypes.c_size_t * 2), ("processes", wintypes.DWORD),
                ("affinity", ctypes.c_size_t), ("classes", wintypes.DWORD * 2), ("io", ctypes.c_uint64 * 6), ("memory", ctypes.c_size_t * 4)]


for name, result, arguments in (
    ("CreateJobObjectW", wintypes.HANDLE, [ctypes.c_void_p, wintypes.LPCWSTR]),
    ("SetInformationJobObject", wintypes.BOOL, [wintypes.HANDLE, ctypes.c_int, ctypes.c_void_p, wintypes.DWORD]),
    ("AssignProcessToJobObject", wintypes.BOOL, [wintypes.HANDLE, wintypes.HANDLE]),
    ("CreateMutexW", wintypes.HANDLE, [ctypes.c_void_p, wintypes.BOOL, wintypes.LPCWSTR]),
    ("CreateEventW", wintypes.HANDLE, [ctypes.c_void_p, wintypes.BOOL, wintypes.BOOL, wintypes.LPCWSTR]),
    ("SetEvent", wintypes.BOOL, [wintypes.HANDLE]),
    ("WaitForSingleObject", wintypes.DWORD, [wintypes.HANDLE, wintypes.DWORD]),
):
    getattr(kernel32, name).restype = result
    getattr(kernel32, name).argtypes = arguments


def as_program(name: str) -> None:
    """The taskbar groups the windows under this name and not under Python."""
    shell32.SetCurrentProcessExplicitAppUserModelID(ctypes.c_wchar_p(name))


def first_copy(name: str) -> bool:
    first_copy.handle = kernel32.CreateMutexW(None, False, f"Local\\{name}")
    return ctypes.get_last_error() != 183


class Signal:
    """A named event: a second start of the program tells the first one what the human wanted."""

    def __init__(self, name: str):
        self.handle = kernel32.CreateEventW(None, False, False, f"Local\\{name}")

    def send(self) -> None:
        kernel32.SetEvent(self.handle)

    def wait(self, milliseconds: int) -> bool:
        return kernel32.WaitForSingleObject(self.handle, milliseconds) == 0


def rect_of(hwnd: int) -> Rect:
    r = wintypes.RECT()
    user32.GetWindowRect(hwnd, ctypes.byref(r))
    return r.left, r.top, r.right, r.bottom


def cursor() -> tuple[int, int]:
    p = wintypes.POINT()
    user32.GetCursorPos(ctypes.byref(p))
    return p.x, p.y


def pressed(key: int) -> bool:
    return bool(user32.GetAsyncKeyState(key) & 0x8000)


def scale_of(hwnd: int) -> float:
    return (user32.GetDpiForWindow(hwnd) or 96) / 96


def work_area(rect: Rect, nearest: bool = True) -> Rect | None:
    """The usable part of the monitor that holds rect; without nearest, None when no monitor does."""
    r = wintypes.RECT(*rect)
    monitor = user32.MonitorFromRect(ctypes.byref(r), 2 if nearest else 0)
    info = MonitorInfo(size=ctypes.sizeof(MonitorInfo))
    if not monitor or not user32.GetMonitorInfoW(monitor, ctypes.byref(info)):
        return None
    return info.work.left, info.work.top, info.work.right, info.work.bottom


def place(hwnd: int, x: int, y: int, width: int, height: int) -> None:
    # -1 as a pointer: always on top; 0x10: without taking the focus.
    user32.SetWindowPos(hwnd, wintypes.HWND(-1), x, y, width, height, 0x10)


def make_overlay(hwnd: int) -> None:
    """On top of everything, not in the taskbar, never focused, and the mouse passes through."""
    user32.ShowWindow(hwnd, 0)
    style = user32.GetWindowLongPtrW(hwnd, EXSTYLE)
    user32.SetWindowLongPtrW(hwnd, EXSTYLE, (style | TOPMOST | CLICK_THROUGH | TOOL | LAYERED | NO_FOCUS) & ~IN_TASKBAR)
    user32.SetLayeredWindowAttributes(hwnd, 0, 245, 2)


def click_through(hwnd: int, on: bool) -> None:
    style = user32.GetWindowLongPtrW(hwnd, EXSTYLE)
    user32.SetWindowLongPtrW(hwnd, EXSTYLE, style | CLICK_THROUGH if on else style & ~CLICK_THROUGH)


def show(hwnd: int, on: bool) -> None:
    user32.ShowWindow(hwnd, 4 if on else 0)


def bring_forward(hwnd: int) -> None:
    if user32.IsIconic(hwnd):
        user32.ShowWindow(hwnd, 9)
    if not user32.SetForegroundWindow(hwnd):
        # Windows lets a program in the background come forward only right after a key press.
        user32.keybd_event(ALT, 0, 0, 0)
        user32.keybd_event(ALT, 0, 2, 0)
        user32.SetForegroundWindow(hwnd)


def language() -> str:
    return "pl" if kernel32.GetUserDefaultUILanguage() & 0x3FF == 0x15 else "en"


def hold_wsl(distro: str) -> subprocess.Popen | None:
    """A hidden process in WSL. WSL stops by itself when no Windows program uses it, whatever services run in it;
    this one starts it and keeps it up, and ending it lets WSL go to sleep unless something else uses it."""
    try:
        hold = subprocess.Popen(["wsl.exe", "-d", distro, "--exec", "/bin/sleep", "infinity"], stdin=subprocess.DEVNULL,
                                stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, creationflags=NO_WINDOW)
    except OSError:
        return None
    # The job ends the hold together with this program, also when the program is killed.
    limits = JobLimits(flags=0x2000)
    hold_wsl.job = kernel32.CreateJobObjectW(None, None)
    kernel32.SetInformationJobObject(hold_wsl.job, 9, ctypes.byref(limits), ctypes.sizeof(limits))
    kernel32.AssignProcessToJobObject(hold_wsl.job, int(hold._handle))
    return hold


SHORTCUT = ("$s=(New-Object -ComObject WScript.Shell).CreateShortcut($env:K_LINK);$s.TargetPath=$env:K_TARGET;"
            "$s.Arguments=$env:K_ARGS;$s.WorkingDirectory=$env:K_DIR;$s.Save()")


def make_shortcut(link: str, target: str, arguments: str, directory: str) -> None:
    subprocess.run(["powershell.exe", "-NoProfile", "-Command", SHORTCUT], creationflags=NO_WINDOW, timeout=30, check=False,
                   env=dict(os.environ, K_LINK=link, K_TARGET=target, K_ARGS=arguments, K_DIR=directory))
