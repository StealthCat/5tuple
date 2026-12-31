"""Ways to run a collector: a local command, or the `collector` Compose service."""
import json
import os
import signal
import subprocess
import tempfile
import time

SETTINGS = ("FLOWWATCH_BIND", "FLOWWATCH_EXPORTER", "FLOWWATCH_INTERVAL")
SERVICE = "collector"


class TargetError(RuntimeError):
    """The lab itself could not proceed; says nothing about collector behaviour."""


def _env(settings, extra=None):
    env = {k: v for k, v in os.environ.items() if k not in SETTINGS and k != "COMPOSE_FILE"}
    return {**env, **settings, **(extra or {})}


class ProcessTarget:
    kind = "process"

    def __init__(self, cmd, settings, extra_env=None):
        self.cmd, self.settings, self.extra = cmd, settings, extra_env
        self.dir = tempfile.TemporaryDirectory(prefix="flowlab-")
        self.out, self.err = (os.path.join(self.dir.name, n) for n in ("out", "err"))
        self.proc = None

    def describe(self):
        return {"command": self.cmd}

    def prepare(self):
        pass

    def start(self):
        with open(self.out, "ab") as o, open(self.err, "ab") as e:
            self.proc = subprocess.Popen(self.cmd, env=_env(self.settings, self.extra),
                                         stdin=subprocess.DEVNULL, stdout=o, stderr=e)

    def running(self):
        return self.proc is not None and self.proc.poll() is None

    def pid(self):
        return self.proc.pid

    def stop(self):
        began = time.monotonic()
        self.proc.send_signal(signal.SIGTERM)
        try:
            code = self.proc.wait(10)
        except subprocess.TimeoutExpired:
            self.proc.kill()
            self.proc.wait()
            code = 137
        return code, time.monotonic() - began

    def logs(self):
        with open(self.out, "rb") as o, open(self.err, "rb") as e:
            return o.read(), e.read()

    def try_start(self, settings):
        """Run with bad settings. Returns (exit code or None if it kept running, stdout)."""
        p = subprocess.Popen(self.cmd, env=_env(settings, self.extra), stdin=subprocess.DEVNULL,
                             stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        try:
            out, _ = p.communicate(timeout=5)
            return p.returncode, out
        except subprocess.TimeoutExpired:
            p.kill()
            return None, p.communicate()[0]

    def cleanup(self):
        if self.running():
            self.proc.kill()
            self.proc.wait()
        self.dir.cleanup()
        return []


class ComposeTarget:
    kind = "compose"

    def __init__(self, compose_file, settings):
        self.file, self.settings = os.path.abspath(compose_file), settings
        self.project = f"flowwatch-lab-{os.getpid()}"
        self.cid = None
        self.dir = tempfile.TemporaryDirectory(prefix="flowlab-")

    def _run(self, args, settings=None, timeout=60, check=True):
        try:
            p = subprocess.run(args, env=_env(self.settings if settings is None else settings),
                               stdin=subprocess.DEVNULL, capture_output=True, timeout=timeout)
        except (OSError, subprocess.TimeoutExpired) as e:
            raise TargetError(f"{' '.join(args[:3])}: {e}") from e
        if check and p.returncode:
            raise TargetError(f"{' '.join(args)}\n{p.stderr.decode(errors='replace')[-2000:]}")
        return p

    def _compose(self, *args, file=None, **kw):
        # An empty --env-file keeps an operator's real .env out of the test.
        return self._run(["docker", "compose", "--env-file", os.devnull, "-p", self.project,
                          "-f", file or self.file, *args], **kw)

    def describe(self):
        return {"compose_file": self.file, "project": self.project}

    def prepare(self):
        self.config = json.loads(self._compose("config", "--format", "json").stdout)
        if SERVICE not in self.config.get("services", {}):
            raise TargetError(f"no `{SERVICE}` service in {self.file}")
        name = self.config["services"][SERVICE].get("container_name")
        if name and self._run(["docker", "ps", "-aq", "-f", f"name=^/{name}$"]).stdout.strip():
            raise TargetError(f"container {name} already exists; use a disposable host")
        if "build" in self.config["services"][SERVICE]:
            self._compose("build", SERVICE, timeout=900)

    def start(self):
        self._compose("up", "-d", "--no-deps", "--no-build", SERVICE, timeout=300)
        self.cid = self._compose("ps", "-aq", SERVICE).stdout.decode().strip()

    def inspect(self):
        return json.loads(self._run(["docker", "inspect", self.cid]).stdout)[0]

    def running(self):
        return self.cid is not None and self.inspect()["State"]["Running"]

    def pid(self):
        return self.inspect()["State"]["Pid"]

    def stop(self):
        began = time.monotonic()
        self._compose("stop", "-t", "10", SERVICE)
        return self.inspect()["State"]["ExitCode"], time.monotonic() - began

    def logs(self):
        p = self._run(["docker", "logs", self.cid])
        return p.stdout, p.stderr

    def _try(self, file, settings):
        name = f"{self.project}-try"
        args = ["docker", "compose", "--env-file", os.devnull, "-p", self.project, "-f", file,
                "run", "--rm", "-T", "--no-deps", "--name", name, SERVICE]
        p = subprocess.Popen(args, env=_env(settings), stdin=subprocess.DEVNULL,
                             stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        try:
            out, _ = p.communicate(timeout=15)
            return p.returncode, out
        except subprocess.TimeoutExpired:
            self._run(["docker", "rm", "-f", name], check=False)
            p.kill()
            return None, p.communicate()[0]

    def try_start(self, settings):
        """Try the Compose file as shipped, then the image itself.

        `${VAR:?}` in Compose can hide a collector that does not check its own
        settings, so the second run uses the resolved config with the setting edited.
        """
        code, out = self._try(self.file, settings)
        if code in (None, 0) or out.strip():
            return code, out
        config = json.loads(json.dumps(self.config))
        env = config["services"][SERVICE].setdefault("environment", {})
        for k in SETTINGS:
            env.pop(k, None)
            if k in settings:
                env[k] = settings[k]
        path = os.path.join(self.dir.name, "edited.json")
        with open(path, "w") as f:
            json.dump(config, f)
        return self._try(path, settings)

    def cleanup(self):
        """Remove everything this project created; return whatever is left behind."""
        self._compose("down", "-v", "--remove-orphans", "--rmi", "local", "-t", "5", check=False)
        self.dir.cleanup()
        label = f"label=com.docker.compose.project={self.project}"
        left = []
        for kind, args in (("container", ["ps", "-aq"]), ("volume", ["volume", "ls", "-q"]),
                           ("network", ["network", "ls", "-q"])):
            ids = self._run(["docker", *args, "-f", label]).stdout.decode().split()
            left += [f"{kind} {i}" for i in ids]
        return left
