"""Build the clock-controlled Spread binary without changing production sources."""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile

root = Path(__file__).resolve().parents[3]
with tempfile.TemporaryDirectory(prefix="charmd-clock-build-") as temporary:
    overlay = Path(temporary) / "overlay.json"
    overlay.write_text(json.dumps({"Replace": {
        str(root / "internals/overlord/runtimestate/timing.go"):
            str(root / "tests/spread/clock/timing.go"),
    }}))
    subprocess.run(["go", "build", "-tags=spreadclock", "-overlay", str(overlay),
                    "-o", sys.argv[1], "./cmd/charmd"],
                   cwd=root, env={**os.environ, "CGO_ENABLED": "0", "GOOS": "linux"}, check=True)
