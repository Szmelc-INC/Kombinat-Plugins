"""Kombinat for Windows, without a console: pythonw Kombinat.pyw [--hidden | --quit]."""
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

from kombinat_desktop.app import main  # noqa: E402

if __name__ == "__main__":
    main(sys.argv[1:])
