#!/usr/bin/env python3
"""Refresh the measured values in the model catalog from the public Ollama registry.

People edit internal/models/catalog.json for names, descriptions, licenses, contexts
and references. This tool fills in what must not be typed by hand: manifest digests,
download sizes, the model's context length, context memory and minimum memory.
It reads manifests and the start of each model file, never full weights.

    scripts/update-model-catalog.py          rewrite the catalog
    scripts/update-model-catalog.py --check  compare only; exit 1 when it differs
"""
import argparse
from concurrent.futures import ThreadPoolExecutor
import copy
from datetime import date
import hashlib
import json
from pathlib import Path
import re
import struct
import sys
import time
import urllib.error
import urllib.request

CATALOG = Path(__file__).resolve().parents[1] / "internal/models/catalog.json"
REGISTRY = "https://registry.ollama.ai/v2/library"
MANIFEST = "application/vnd.docker.distribution.manifest.v2+json"
REFERENCE = re.compile(r"([a-z0-9][a-z0-9._-]{0,63}):([A-Za-z0-9][A-Za-z0-9._-]{0,63})")
DIGEST = re.compile(r"sha256:[0-9a-f]{64}")
HEADER_BYTES = 1024 * 1024  # GGUF metadata starts here; the values we need usually precede the tokenizer
LONG_HEADER_BYTES = 32 * 1024 * 1024  # some files write a value after the tokenizer's lists
SMALL_BYTES = 1024 * 1024  # manifests and configuration blobs
OVERHEAD = 512 * 1024 * 1024  # keep equal to engineOverhead in internal/models/fit.go


def fetch(url, limit, headers=None):
    request = urllib.request.Request(url, headers={"User-Agent": "model-catalog-updater/1", **(headers or {})})
    for attempt in range(3):
        try:
            with urllib.request.urlopen(request, timeout=40) as response:
                return response.read(limit)
        except urllib.error.HTTPError:
            raise  # an answer, such as an unknown tag, does not change on a retry
        except OSError:  # the registry drops a connection now and then
            if attempt == 2:
                raise
            time.sleep(1 + attempt)


def blob(model, layer):
    digest = layer["digest"]
    if not DIGEST.fullmatch(digest) or layer["size"] > SMALL_BYTES:
        raise ValueError(f"{model}: unexpected blob {digest}")
    data = fetch(f"{REGISTRY}/{model}/blobs/{digest}", SMALL_BYTES + 1)
    if "sha256:" + hashlib.sha256(data).hexdigest() != digest:
        raise ValueError(f"{model}: blob {digest} does not match its digest")
    return json.loads(data)


class Metadata:
    """Read GGUF key-value metadata, by default only up to the tokenizer, whose lists are large."""

    SCALARS = {0: "B", 1: "b", 2: "H", 3: "h", 4: "I", 5: "i", 6: "f", 7: "?", 10: "Q", 11: "q", 12: "d"}

    def __init__(self, data, whole=False):
        self.data, self.at = data, 4
        if data[:4] != b"GGUF":
            raise ValueError("the model file is not GGUF")
        self.scalar("I")
        self.scalar("Q")
        self.values = {}
        for _ in range(self.scalar("Q")):
            key = self.text()
            if key.startswith("tokenizer.") and not whole:
                break
            self.values[key] = self.value(self.scalar("I"))

    def scalar(self, code):
        value = struct.unpack_from("<" + code, self.data, self.at)[0]
        self.at += struct.calcsize("<" + code)
        return value

    def text(self):
        size = self.scalar("Q")
        value = self.data[self.at:self.at + size]
        if len(value) != size:
            raise ValueError("the model metadata is longer than expected")
        self.at += size
        return value.decode("utf-8", "replace")

    def value(self, kind):
        if kind == 8:
            return self.text()
        if kind == 9:
            item = self.scalar("I")
            return [self.value(item) for _ in range(self.scalar("Q"))]
        return self.scalar(self.SCALARS[kind])


def describe(values):
    """Return context length, context memory per token and active parameter share."""
    arch = values["general.architecture"]

    def get(name, default=None):
        value = values.get(f"{arch}.{name}", default)
        if value is None:
            raise ValueError(f"{arch}.{name} is missing from the model metadata")
        return value

    layers, heads, width = get("block_count"), get("attention.head_count"), get("embedding_length")
    kv_heads = get("attention.head_count_kv", heads)
    if not isinstance(kv_heads, list):
        kv_heads = [kv_heads] * layers
    key, value = get("attention.key_length", width // heads), get("attention.value_length", width // heads)
    sizes = [key + value] * layers
    windowed = get("attention.sliding_window_pattern", [])
    if windowed:
        window = get("attention.key_length_swa", key) + get("attention.value_length_swa", value)
        sizes = [window if small else key + value for small in windowed]
    if len(kv_heads) != layers or len(sizes) != layers:
        raise ValueError(f"{arch}: the metadata does not describe every layer")
    # Each layer keeps a 16-bit key and value per token. This is a deliberate upper
    # bound for three kinds of model: hybrid ones (qwen35) keep a small fixed state
    # instead in most layers, sliding-window ones (gemma4) stop growing at the
    # window, and embedding ones keep no context at all but need work buffers that
    # grow with it. Counting every layer in full never underestimates them.
    per_token = 2 * sum(count * size for count, size in zip(kv_heads, sizes))

    active = None
    experts = get("expert_count", 0)
    if experts:
        # Three matrices per expert; only expert_used_count experts run per token.
        weights = layers * experts * 3 * width * get("expert_feed_forward_length")
        active = lambda total: -(-100 * (total - weights + weights * get("expert_used_count") // experts) // total)
    return get("context_length"), per_token, active


def parameters(text):
    match = re.fullmatch(r"([0-9.]+)([MB])", text)
    if not match:
        raise ValueError(f"unexpected parameter count {text!r}")
    return int(float(match[1]) * {"M": 10**6, "B": 10**9}[match[2]])


def inspect(quant):
    reference = quant["reference"]
    match = REFERENCE.fullmatch(reference)
    if not match:
        raise ValueError(f"{reference}: not a valid Ollama reference")
    model, tag = match.groups()
    raw = fetch(f"{REGISTRY}/{model}/manifests/{tag}", SMALL_BYTES, {"Accept": MANIFEST})
    manifest = json.loads(raw)
    config = blob(model, manifest["config"])
    if config["file_type"].upper() != quant["name"].upper():
        raise ValueError(f"{reference}: the registry says {config['file_type']}, the catalog says {quant['name']}")
    weights = [layer for layer in manifest["layers"] if layer["mediaType"].endswith("image.model")]
    if len(weights) != 1 or not DIGEST.fullmatch(weights[0]["digest"]):
        raise ValueError(f"{reference}: expected exactly one model file")
    start = lambda size: fetch(f"{REGISTRY}/{model}/blobs/{weights[0]['digest']}", size, {"Range": f"bytes=0-{size - 1}"})
    values = Metadata(start(HEADER_BYTES)).values
    if f"{values['general.architecture']}.context_length" not in values:
        values = Metadata(start(LONG_HEADER_BYTES), whole=True).values
    length, per_token, active = describe(values)
    # A num_ctx stored with the model overrides the context Hakopod asks for. It is
    # harmless only at or above the model's own limit, where the engine caps it.
    for layer in manifest["layers"]:
        if layer["mediaType"].endswith("image.params") and blob(model, layer).get("num_ctx", length) < length:
            raise ValueError(f"{reference}: the model sets its own smaller context")
    return {
        # Ollama reports the SHA-256 of the manifest bytes as the model's digest.
        "digest": hashlib.sha256(raw).hexdigest(),
        "download_bytes": sum(layer["size"] for layer in manifest["layers"]) + manifest["config"]["size"],
        "context_length": length,
        "bytes_per_token": per_token,
        "active_percent": active(parameters(config["model_type"])) if active else 0,
    }


def needed(weights, context, per_token):
    total = weights + context * per_token + OVERHEAD
    return total + (total + 9) // 10


def refresh(catalog):
    updated = copy.deepcopy(catalog)
    quants = [quant for entry in updated["items"] for quant in entry["quants"]]
    with ThreadPoolExecutor(8) as pool:
        found = iter(list(pool.map(inspect, quants)))
    for entry in updated["items"]:
        results = [next(found) for _ in entry["quants"]]
        entry["context_length"] = min(result["context_length"] for result in results)
        entry["bytes_per_token"] = max(result["bytes_per_token"] for result in results)
        entry.pop("active_percent", None)
        if share := max(result["active_percent"] for result in results):
            entry["active_percent"] = share
        for quant, result in zip(entry["quants"], results):
            quant["digest"], quant["download_bytes"] = result["digest"], result["download_bytes"]
            minimum = needed(result["download_bytes"], entry["default_context"], entry["bytes_per_token"])
            quant["minimum_ram_bytes"] = quant["minimum_vram_bytes"] = minimum
    return updated


def differences(before, after):
    for old, new in zip(before["items"], after["items"]):
        for key in sorted({*old, *new} - {"quants"}):
            if old.get(key) != new.get(key):
                yield f"{old['id']} {key}: {old.get(key)} -> {new.get(key)}"
        for was, now in zip(old["quants"], new["quants"]):
            for key in now:
                if was.get(key) != now[key]:
                    yield f"{now['reference']} {key}: {was.get(key)} -> {now[key]}"


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--check", action="store_true", help="compare with the registry without writing")
    arguments = parser.parse_args()
    catalog = json.loads(CATALOG.read_text())
    try:
        updated = refresh(catalog)
    except (OSError, ValueError, KeyError, struct.error) as error:
        sys.exit(f"Could not read the Ollama registry: {error}")
    changes = list(differences(catalog, updated))
    count = sum(len(entry["quants"]) for entry in catalog["items"])
    if not changes:
        print(f"The catalog matches the registry: {len(catalog['items'])} models, {count} downloads.")
        return
    print("\n".join(changes))
    if arguments.check:
        sys.exit("The catalog differs from the registry. Run scripts/update-model-catalog.py and review the changes.")
    updated["version"] = date.today().isoformat()
    CATALOG.write_text(json.dumps(updated, indent=2, ensure_ascii=False) + "\n")
    print(f"Updated {CATALOG.name}. Review the changes before committing them.")


if __name__ == "__main__":
    main()
