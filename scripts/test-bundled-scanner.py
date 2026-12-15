#!/usr/bin/env python3
"""Exercise the bundled scanner against archives and embedded ARJ candidates in its sandbox."""

import fcntl
import gzip
import io
import os
import struct
import subprocess
import sys
import tarfile
import zipfile
import zlib


EICAR = (
    b"X5O!P%@AP[4\\PZX54(P^)7CC)7}$"
    b"EICAR-STANDARD-ANTIVIRUS-TEST-FILE!$H+H*"
)
PADDING_SIZE = 66 * 1024 * 1024
OVERSIZE_CANDIDATE_INPUT_SIZE = 520 * 1024 * 1024
ARJ_MARKER = b"\x60\xea"
BINARY_PREFIX = b"Xirang harmless binary fixture\x00" * 4
EICAR_OUTPUT = b"/proc/self/fd/3: Eicar-Test-Signature FOUND\n"
CASES = {
    "clean": (0, b""),
    "infected": (1, EICAR_OUTPUT),
    "embedded-oversize-clean": (0, b""),
    "embedded-oversize-then-eicar": (1, EICAR_OUTPUT),
    "embedded-valid-clean": (0, b""),
    "embedded-valid-eicar": (1, EICAR_OUTPUT),
    "embedded-truncated-main": (2, b""),
    "embedded-truncated-file": (2, b""),
    "top-level-oversize": (2, b""),
}


class ZeroStream:
    def read(self, size):
        return bytes(size)


def arj_header(body):
    return (ARJ_MARKER + struct.pack("<H", len(body)) + body
            + struct.pack("<I", zlib.crc32(body)) + b"\x00\x00")


def arj_archive(payload, compressed=True):
    # For the detection cases, EICAR requires ARJ and gzip processing.
    member = gzip.compress(payload, mtime=0) if compressed else payload
    name = b"payload.gz" if compressed else b"payload.bin"
    file_body = (struct.pack("<8B4I3H", 30, 11, 2, 0, 0, 0, 0, 0,
                             0, len(member), len(member), zlib.crc32(member),
                             0, 0, 0)
                 + name + b"\x00\x00")
    file_record = arj_header(file_body) + member + ARJ_MARKER + b"\x00\x00"
    main_name = b"fixture.arj\x00\x00"
    main_size = 4 + 30 + len(main_name) + 4 + 2 + len(file_record)
    main_body = (struct.pack("<8B4I3H", 30, 11, 2, 0, 0, 0, 2, 0,
                             0, 0, main_size, 0, 0, 0, 0) + main_name)
    return arj_header(main_body) + file_record


def oversize_arj_candidate():
    # Match the embedded ARJ signature and the observed impossible main size.
    return ARJ_MARKER + struct.pack("<H", 35299) + bytes((43, 11, 2, 0, 0, 0, 2, 0)) + bytes(48)


def small_input(kind):
    candidate = oversize_arj_candidate()
    if kind == "embedded-oversize-clean":
        return BINARY_PREFIX + candidate
    if kind == "top-level-oversize":
        return candidate
    if kind == "embedded-truncated-main":
        # A plausible header size but not enough bytes to read the main header.
        return BINARY_PREFIX + ARJ_MARKER + struct.pack("<H", 43) + bytes((30, 11, 2, 0, 0, 0, 2, 0))
    if kind == "embedded-truncated-file":
        # Main header is complete; the stored member is cut short.
        archive = arj_archive(b"harmless file", compressed=False)
        return BINARY_PREFIX + archive[:-8]
    if kind in ("embedded-valid-clean", "embedded-valid-eicar"):
        payload = b"harmless file" if kind == "embedded-valid-clean" else EICAR
        return BINARY_PREFIX + arj_archive(payload)
    if kind == "embedded-oversize-then-eicar":
        return BINARY_PREFIX + candidate + arj_archive(EICAR)
    raise ValueError(f"unknown scan case: {kind}")


def scan(kind):
    if os.getuid() != 10003 or os.getgid() != 10003:
        raise RuntimeError("scanner smoke must run as UID/GID 10003")
    shm = os.statvfs("/dev/shm")
    if shm.f_blocks * shm.f_frsize != 64 * 1024 * 1024:
        raise RuntimeError("scanner smoke requires the default 64 MiB /dev/shm")

    root = "/dev/shm/xirang-asset-jobs"
    os.makedirs(root, mode=0o700)
    job = os.path.join(root, "job-" + kind)
    os.mkdir(job, 0o700)
    for name in ("home", "output"):
        os.mkdir(os.path.join(job, name), 0o700)

    input_write = os.memfd_create("xirang-input", os.MFD_CLOEXEC | os.MFD_ALLOW_SEALING)
    with os.fdopen(os.dup(input_write), "wb") as target:
        if kind in ("clean", "infected"):
            nested = io.BytesIO()
            with zipfile.ZipFile(nested, "w", compression=zipfile.ZIP_DEFLATED) as archive:
                archive.writestr("payload.bin", b"harmless file" if kind == "clean" else EICAR)
            zip_data = nested.getvalue()
            with gzip.GzipFile(fileobj=target, mode="wb", mtime=0) as compressed:
                with tarfile.open(fileobj=compressed, mode="w|") as archive:
                    padding = tarfile.TarInfo("padding.bin")
                    padding.size = PADDING_SIZE
                    archive.addfile(padding, ZeroStream())
                    member = tarfile.TarInfo("nested.zip")
                    member.size = len(zip_data)
                    archive.addfile(member, io.BytesIO(zip_data))
        else:
            target.write(small_input(kind))
    if kind == "embedded-oversize-clean":
        # A false recursive scan would charge over half of the 1 GiB budget twice.
        os.ftruncate(input_write, OVERSIZE_CANDIDATE_INPUT_SIZE)
    os.fchmod(input_write, 0o400)
    fcntl.fcntl(input_write, fcntl.F_ADD_SEALS,
                fcntl.F_SEAL_WRITE | fcntl.F_SEAL_GROW | fcntl.F_SEAL_SHRINK | fcntl.F_SEAL_SEAL)
    input_read = os.open("/proc/self/fd/" + str(input_write), os.O_RDONLY | os.O_CLOEXEC)
    os.close(input_write)
    padding_size = PADDING_SIZE if kind in ("clean", "infected") else 0
    print(f"{kind}: uid={os.getuid()} gid={os.getgid()} input_bytes={os.fstat(input_read).st_size} "
          f"padding_bytes={padding_size} shm_bytes={shm.f_blocks * shm.f_frsize}", flush=True)
    os.dup2(input_read, 3, inheritable=True)
    if input_read != 3:
        os.close(input_read)

    os.chdir(job)
    with open("/usr/local/share/xirang/bundled-processing-fingerprint", encoding="ascii") as pin:
        seed = pin.read().strip()
    generation = os.environ.get("XIRANG_BUNDLED_DEFINITION", seed)
    env = dict(os.environ, HOME=job + "/home", XIRANG_OUTPUT_DIR=job + "/output",
               XIRANG_BUNDLED_DEFINITION=generation,
               XIRANG_INPUT_MODE="path", XIRANG_INPUT_PATH="/proc/self/fd/3",
               XIRANG_BUNDLED_WORKSPACE="1", XIRANG_RLIMIT_CPU_SECONDS="600",
               XIRANG_RLIMIT_MEMORY_BYTES=str(2 << 30), XIRANG_RLIMIT_FSIZE_BYTES=str(1024 << 20),
               XIRANG_RLIMIT_PROCESSES="16")
    result = subprocess.run(
        ["/usr/local/bin/asset-tool-sandbox", "--executable-id", "clamscan",
         "--arg-profile", "clam_scan_v1"],
        env=env, pass_fds=(3,), stdout=subprocess.PIPE, stderr=subprocess.PIPE,
    )
    os.close(3)
    expected_code, expected_stdout = CASES[kind]
    if result.returncode != expected_code or result.stdout != expected_stdout or result.stderr:
        raise RuntimeError(f"{kind} scan failed: exit={result.returncode}, "
                           f"stdout={result.stdout!r}, stderr={result.stderr!r}")
    for directory, _, files in os.walk("/dev/shm"):
        for name in files:
            path = os.path.join(directory, name)
            if os.path.getsize(path):
                raise RuntimeError(f"scanner left a payload file: {path}")
    print(f"{kind}: scan passed (exit {result.returncode})", flush=True)


def main():
    if len(sys.argv) == 3 and sys.argv[1] == "--inside" and sys.argv[2] in CASES:
        scan(sys.argv[2])
        return
    if len(sys.argv) != 2:
        raise SystemExit("usage: test-bundled-scanner.py IMAGE")
    with open(__file__, "rb") as source:
        script = source.read()
    for kind in CASES:
        subprocess.run(
            ["docker", "run", "--rm", "-i", "--pull=never", "--network", "none", "--read-only",
             "--cap-drop", "ALL", "--security-opt", "no-new-privileges=true", "--user", "10003:10003",
             "--entrypoint", "/usr/bin/python3", sys.argv[1], "-", "--inside", kind],
            input=script, check=True,
        )


if __name__ == "__main__":
    main()
