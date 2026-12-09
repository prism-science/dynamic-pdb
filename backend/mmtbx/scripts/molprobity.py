"""MolProbity clashscore and MolProbity score of a model, with mmtbx's validation modules.

The values are the ones molprobity.molprobity reports, computed with the modules it calls,
without the geometry restraints it also builds (they need a monomer library for every residue
and are not part of either value):
  - clashscore: mmtbx.validation.clashscore, Reduce + Probe with MolProbity's flags: serious
    clashes (overlap >= 0.4 A) per 1000 atoms, hydrogens included;
  - rotamer outliers (%): mmtbx.validation.rotalyze (Top8000);
  - Ramachandran favoured (%): mmtbx.validation.ramalyze (Top8000);
  - MolProbity score: mmtbx.validation.utils.molprobity_score of those three, the function
    mmtbx.model.statistics uses for molprobity.molprobity's summary.

Hydrogens are always stripped and rebuilt with Reduce: with any hydrogen already in the file,
mmtbx would skip Reduce and score the file's own, often partial, hydrogens. --hydrogen-positions
says where Reduce puts them: "electron" (electron-cloud X-H distances, for X-ray and electron
diffraction) or "nuclear" (for neutron diffraction).

Alternate conformers follow mmtbx: Probe counts no clash between atoms of different altlocs,
rotalyze scores every altloc, ramalyze only altloc blank or A.

A file with several MODEL records gets no value from one pass: it would mix the first model's
clashscore with rotamer and Ramachandran figures pooled over all models. --per-member scores an
Ensemble instead: each MODEL record alone, with the same rules, and the model's values are the
means over its members with equal weights. Ensemble refinement writes every member at occupancy
1/N, and Probe ignores contacts whose occupancies sum to 1 or less, so a member whose atoms share
one occupancy is scored at occupancy 1. The result then also carries each member's values, keyed
by its PDB model number, and the spread of the two MolProbity values over the members.

Prints one JSON object on stdout. Exit code 0 means the JSON says what happened: "ok" with the
values (a value the model cannot have is null, with its reason in "unavailable"), or "no_value"
with a reason that a rerun cannot change. Exit code 3 means the run hit --memory-limit-mb. Any
other exit is a failure: Reduce or Probe failed, or the tools are not installed as the image
installs them.

--version prints only the "software" and "script" parts, so the job can check the image's cctbx
version before it reads any file.
"""
from __future__ import absolute_import, division, print_function

import argparse
import hashlib
import json
import math
import os
import re
import resource
import shutil
import subprocess
import sys
import tempfile
import time

SCRIPT_NAME = "molprobity.py"
SCRIPT_VERSION = "1"

EXIT_MEMORY_LIMIT = 3

# The MolProbity tools the image installs (backend/mmtbx/Dockerfile, stage molprobity-tools).
TOOLS_DIR = "/opt/molprobity"
TOOLS_MANIFEST = os.path.join(TOOLS_DIR, "VERSIONS.json")
HET_DICTIONARY = os.path.join(TOOLS_DIR, "share", "reduce_wwPDB_het_dict.txt")
TOOL_COMMITS = ("reduce_commit", "probe_commit", "reference_data_commit", "geostd_commit")

HYDROGEN_POSITIONS = ("electron", "nuclear")

# Residues Reduce adds hydrogens to without an entry in its het dictionary.
STANDARD_RESIDUES = frozenset((
  "ALA", "ARG", "ASN", "ASP", "CYS", "GLN", "GLU", "GLY", "HIS", "ILE", "LEU", "LYS",
  "MET", "PHE", "PRO", "SER", "THR", "TRP", "TYR", "VAL", "MSE",
  "A", "C", "G", "U", "DA", "DC", "DG", "DT", "HOH", "DOD",
))

# Reasons for "no_value". The Go job lists the same set (internal/mmtbx/molprobity.go).
REASON_MODEL_FILE_UNREADABLE = "model_file_unreadable"
REASON_NO_ATOMS = "no_atoms"
REASON_MULTIPLE_MODELS = "multiple_models"
REASON_ENSEMBLE_WITHOUT_MODEL_RECORDS = "ensemble_without_model_records"
REASON_MEMBER_OCCUPANCY_MIXED = "member_occupancy_mixed"

# Reasons a single value is null. The Go job lists the same set.
UNAVAILABLE_NO_PROBE_ATOMS = "no_probe_atoms"
UNAVAILABLE_NO_ROTAMER_RESIDUES = "no_rotamer_residues"
UNAVAILABLE_NO_RAMACHANDRAN_RESIDUES = "no_ramachandran_residues"
UNAVAILABLE_MEMBER_VALUES_MISSING = "member_values_missing"

VALUE_KEYS = ("clashscore", "molprobity_score", "rotamer_outliers_percent", "ramachandran_favored_percent")
# The values whose spread over an Ensemble's members the result reports.
SPREAD_KEYS = ("clashscore", "molprobity_score")

# Settings recorded in every result. Changing one changes what the values mean: bump
# SCRIPT_VERSION with it.
EXISTING_HYDROGENS = "rebuilt with Reduce"
ALTLOC_RULES = ("no clash between atoms of different altlocs; every altloc scored for rotamers; "
                "only altloc blank or A for Ramachandran")
PROBE_OCCUPANCY_RULE = "atoms with occupancy <= 0.01 are left out of Probe's contacts"
MEMBER_OCCUPANCY_RULE = ("a member whose atoms share one occupancy (Ensemble refinement writes 1/N, "
                         "which a PDB file's two decimals make 0.00 above 200 members) is scored at "
                         "occupancy 1; a member with mixed occupancies gives no value")
SPREAD_RULE = "population standard deviation over the members (divides by N)"
# Occupancies closer than this are one occupancy (PDB files keep two decimals).
OCCUPANCY_TOLERANCE = 1e-6
# A PDB model number as members are keyed: a positive integer without a sign or leading zeros.
MODEL_NUMBER = re.compile(r"[1-9][0-9]*")


class NoValue(Exception):
  """The model file cannot give a value; a rerun on the same file gives the same answer."""

  def __init__(self, reason, detail):
    Exception.__init__(self, "%s: %s" % (reason, detail))
    self.reason = reason
    self.detail = detail


class ToolsError(Exception):
  """The MolProbity tools are not installed as the image installs them."""


def log(message):
  print(message, file=sys.stderr)
  sys.stderr.flush()


def file_sha256(path):
  digest = hashlib.sha256()
  with open(path, "rb") as handle:
    for chunk in iter(lambda: handle.read(1 << 20), b""):
      digest.update(chunk)
  return digest.hexdigest()


def cctbx_version():
  """The installed cctbx release. Without fail_with_none, a missing version file would give a
  made-up date-based version instead of an error."""
  from libtbx.version import get_version
  version = get_version(fail_with_none=True)
  if version is None:
    raise RuntimeError("the cctbx installation records no version")
  return version


def identity():
  return {
    "software": {"name": "cctbx", "version": cctbx_version()},
    "script": {"name": SCRIPT_NAME, "version": SCRIPT_VERSION, "sha256": file_sha256(__file__)},
  }


def first_output_line(command):
  completed = subprocess.run(command, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                             universal_newlines=True)
  lines = completed.stdout.strip().splitlines()
  if not lines:
    raise ToolsError("%s printed no version" % command[0])
  return lines[0].strip()


def tools():
  """The pinned commits and versions of Reduce, Probe and the reference data, after checking
  that mmtbx finds each of them where it looks."""
  import libtbx.load_env
  from mmtbx.rotamer import rotamer_eval
  env = libtbx.env
  if not (env.has_module("reduce") and env.has_module("probe")):
    raise ToolsError("Reduce and Probe are not registered with libtbx")
  probe = str(env.under_build(os.path.join("probe", "exe", "probe")))
  reduce = shutil.which("molprobity.reduce")
  if reduce is None or not os.access(probe, os.X_OK):
    raise ToolsError("molprobity.reduce is not on PATH, or %s is not executable" % probe)
  if rotamer_eval.find_rotarama_data_dir(optional=True) is None:
    raise ToolsError("the Top8000 rotamer and Ramachandran data are not installed")
  with open(TOOLS_MANIFEST) as handle:
    manifest = json.load(handle)
  found = {}
  for key in TOOL_COMMITS:
    if not manifest.get(key):
      raise ToolsError("%s does not record %s" % (TOOLS_MANIFEST, key))
    found[key] = manifest[key]
  found["reduce_version"] = first_output_line([os.path.join(TOOLS_DIR, "bin", "reduce"), "-version"])
  found["probe_version"] = first_output_line([probe, "-version"])
  return found


def het_dictionary_names():
  names = set()
  with open(HET_DICTIONARY) as handle:
    for line in handle:
      if line.startswith("RESIDUE "):
        names.add(line[10:13].strip())
  if not names:
    raise ToolsError("%s has no RESIDUE records" % HET_DICTIONARY)
  return names


def read_model(path):
  """The model's hierarchy. iotbx raises Sorry and ValueError subclasses for a bad file; a
  MemoryError is the --memory-limit-mb cap, not a bad file, and goes on to main."""
  import iotbx.pdb
  try:
    return iotbx.pdb.input(file_name=path).construct_hierarchy()
  except MemoryError:
    raise
  except Exception as error:
    raise NoValue(REASON_MODEL_FILE_UNREADABLE, str(error))


def hydrogen_count(hierarchy):
  return sum(1 for element in hierarchy.atoms().extract_element()
             if element.strip().upper() in ("H", "D"))


def ligands_without_hydrogen_rules(hierarchy, het_names):
  """Residue names Reduce adds no hydrogens to: their clashes are undercounted."""
  missing = set()
  for name in hierarchy.overall_counts().resnames:
    name = name.strip()
    if name and name not in STANDARD_RESIDUES and name not in het_names:
      missing.add(name)
  return sorted(missing)


def score(hierarchy, nuclear):
  """The four values of a one-model hierarchy, with counts. A value the model cannot have is
  None, and "unavailable" says why."""
  from mmtbx.validation.clashscore import clashscore
  from mmtbx.validation.ramalyze import ramalyze
  from mmtbx.validation.rotalyze import rotalyze
  from mmtbx.validation.utils import molprobity_score

  unavailable = {}
  with open(os.devnull, "w") as quiet:
    clashes = clashscore(pdb_hierarchy=hierarchy, keep_hydrogens=False, nuclear=nuclear,
                         fast=False, condensed_probe=False, out=quiet)
    rotamers = rotalyze(pdb_hierarchy=hierarchy, outliers_only=False, out=quiet, quiet=True)
    ramachandran = ramalyze(pdb_hierarchy=hierarchy, outliers_only=False, out=quiet, quiet=True)

  manager = clashes.probe_clashscore_manager
  clash_value = clashes.get_clashscore()
  # mmtbx gives 0 when Probe counts no atoms: that is no measurement.
  if manager.n_atoms == 0:
    clash_value = None
    unavailable["clashscore"] = UNAVAILABLE_NO_PROBE_ATOMS
  rotamer_outliers = rotamers.percent_outliers if rotamers.n_total > 0 else None
  if rotamer_outliers is None:
    unavailable["rotamer_outliers_percent"] = UNAVAILABLE_NO_ROTAMER_RESIDUES
  ramachandran_favored = ramachandran.percent_favored if ramachandran.n_total > 0 else None
  if ramachandran_favored is None:
    unavailable["ramachandran_favored_percent"] = UNAVAILABLE_NO_RAMACHANDRAN_RESIDUES

  components = (clash_value, rotamer_outliers, ramachandran_favored)
  if None in components:
    score_value = None
    unavailable["molprobity_score"] = next(
      unavailable[key] for key in ("clashscore", "rotamer_outliers_percent", "ramachandran_favored_percent")
      if key in unavailable)
  else:
    score_value = molprobity_score(clashscore=clash_value, rota_out=rotamer_outliers,
                                  rama_fav=ramachandran_favored)
    if score_value is None or not score_value > 0:
      raise RuntimeError("molprobity_score gave %r for %r" % (score_value, components))

  values = {
    "clashscore": clash_value,
    "molprobity_score": score_value,
    "rotamer_outliers_percent": rotamer_outliers,
    "ramachandran_favored_percent": ramachandran_favored,
  }
  counts = {
    "probe_atoms": manager.n_atoms,
    "clashes": len(manager.bad_clashes),
    "rotamer_residues": rotamers.n_total,
    "rotamer_outliers": rotamers.n_outliers,
    "ramachandran_residues": ramachandran.n_total,
    "ramachandran_favored": ramachandran.n_favored,
  }
  return values, unavailable, counts


def member_hierarchies(hierarchy):
  """Each MODEL record of an Ensemble as a hierarchy of its own, at occupancy 1
  (MEMBER_OCCUPANCY_RULE): a list of (PDB model number, hierarchy, occupancy in the file)."""
  import iotbx.pdb.hierarchy
  from scitbx.array_family import flex
  members = []
  for model in hierarchy.models():
    number = model.id.strip()
    if not MODEL_NUMBER.fullmatch(number):
      raise NoValue(REASON_MODEL_FILE_UNREADABLE, "MODEL record %r is not a model number" % number)
    member = iotbx.pdb.hierarchy.root()
    member.append_model(model.detached_copy())
    atoms = member.atoms()
    if atoms.size() == 0:
      raise NoValue(REASON_NO_ATOMS, "member %s has no atoms" % number)
    occupancies = atoms.extract_occ()
    lowest, highest = flex.min(occupancies), flex.max(occupancies)
    if highest - lowest > OCCUPANCY_TOLERANCE:
      raise NoValue(REASON_MEMBER_OCCUPANCY_MIXED,
                    "member %s has occupancies from %.3f to %.3f" % (number, lowest, highest))
    atoms.set_occ(flex.double(atoms.size(), 1.0))
    members.append((number, member, highest))
  numbers = [number for number, _, _ in members]
  if len(set(numbers)) != len(numbers):
    raise NoValue(REASON_MODEL_FILE_UNREADABLE, "two MODEL records share a model number")
  return members


def score_members(members, nuclear):
  """Each member's values, unavailable values and counts, keyed by its PDB model number."""
  scored = {}
  for number, member, occupancy in members:
    started = time.time()
    values, unavailable, counts = score(member, nuclear)
    counts["atoms"] = member.atoms_size()
    scored[number] = {
      "values": values,
      "unavailable": unavailable,
      "counts": counts,
      "occupancy_in_file": occupancy,
      "seconds": round(time.time() - started, 2),
    }
  return scored


def ensemble_values(members):
  """An Ensemble's values from its members': each value's mean over the members with equal
  weights, when every member has it. When none has it for one reason, the model lacks it for that
  reason; otherwise for UNAVAILABLE_MEMBER_VALUES_MISSING. Also the spread of SPREAD_KEYS and the
  members' counts summed."""
  values, unavailable, spread = {}, {}, {}
  for key in VALUE_KEYS:
    present = [member["values"][key] for member in members.values() if member["values"][key] is not None]
    if len(present) == len(members):
      mean = math.fsum(present) / len(present)
      values[key] = mean
      if key in SPREAD_KEYS:
        spread[key] = {
          "n": len(present),
          "mean": mean,
          "sd": math.sqrt(math.fsum((value - mean) ** 2 for value in present) / len(present)),
          "min": min(present),
          "max": max(present),
        }
      continue
    values[key] = None
    reasons = set(member["unavailable"][key] for member in members.values() if key in member["unavailable"])
    if not present and len(reasons) == 1:
      unavailable[key] = reasons.pop()
    else:
      unavailable[key] = UNAVAILABLE_MEMBER_VALUES_MISSING
  counts = {}
  for member in members.values():
    for name, count in member["counts"].items():
      counts[name] = counts.get(name, 0) + count
  return values, unavailable, spread, counts


def compute(args):
  started = time.time()
  hydrogen_positions = args.hydrogen_positions
  nuclear = hydrogen_positions == "nuclear"
  found_tools = tools()
  het_names = het_dictionary_names()
  model_path = os.path.abspath(args.model)
  hierarchy = read_model(model_path)
  models = hierarchy.models()
  if len(models) > 1 and not args.per_member:
    raise NoValue(REASON_MULTIPLE_MODELS,
                  "the file has %d MODEL records; one pass would mix the first model's clashscore "
                  "with figures pooled over all of them" % len(models))
  if len(models) == 0 or hierarchy.atoms_size() == 0:
    raise NoValue(REASON_NO_ATOMS, "the model file has no atoms")
  if len(models) == 1 and args.per_member:
    raise NoValue(REASON_ENSEMBLE_WITHOUT_MODEL_RECORDS,
                  "the file has one MODEL record, so its members are not MODEL records")
  members = member_hierarchies(hierarchy) if args.per_member else None

  # Reduce and Probe write scratch files into the working directory, which the job may mount
  # read-only.
  scratch = tempfile.mkdtemp(prefix="molprobity-")
  previous = os.getcwd()
  os.chdir(scratch)
  try:
    if members is None:
      values, unavailable, counts = score(hierarchy, nuclear)
    else:
      scored = score_members(members, nuclear)
      values, unavailable, spread, counts = ensemble_values(scored)
  finally:
    os.chdir(previous)
    shutil.rmtree(scratch, ignore_errors=True)

  counts["atoms"] = hierarchy.atoms_size()
  counts["hydrogen_atoms_in_file"] = hydrogen_count(hierarchy)
  parameters = {
    "hydrogen_positions": hydrogen_positions,
    "existing_hydrogens": EXISTING_HYDROGENS,
    "altlocs": ALTLOC_RULES,
    "probe_occupancy": PROBE_OCCUPANCY_RULE,
    "tools": found_tools,
    "counts": counts,
    "ligands_without_hydrogen_rules": ligands_without_hydrogen_rules(hierarchy, het_names),
    "model_sha256": file_sha256(model_path),
  }
  result = {"status": "ok", "reason": "", "detail": ""}
  result.update(identity())
  result.update({"values": values, "unavailable": unavailable, "parameters": parameters})
  if members is not None:
    parameters["ensemble"] = {
      "members": len(members),
      "aggregation": "mean over %d members, equal weights" % len(members),
      "member_occupancy": MEMBER_OCCUPANCY_RULE,
      "spread": SPREAD_RULE,
    }
    result["members"] = scored
    result["spread"] = spread
  result["seconds"] = round(time.time() - started, 2)
  return result


def limit_memory(megabytes):
  """Caps the address space, which Reduce and Probe inherit."""
  limit = megabytes * 1024 * 1024
  resource.setrlimit(resource.RLIMIT_AS, (limit, limit))


def main(argv):
  parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
  parser.add_argument("--version", action="store_true",
                      help="print the cctbx and script versions and exit")
  parser.add_argument("--model", help="coordinate file (PDB or mmCIF)")
  parser.add_argument("--per-member", action="store_true",
                      help="score an Ensemble: each MODEL record alone, then the means over the "
                           "members with equal weights")
  parser.add_argument("--hydrogen-positions", choices=HYDROGEN_POSITIONS,
                      help="where Reduce puts hydrogens: electron (X-ray, electron diffraction) "
                           "or nuclear (neutron diffraction)")
  parser.add_argument("--memory-limit-mb", type=int, default=0,
                      help="cap the run's address space; 0 means no cap")
  args = parser.parse_args(argv)

  if args.version:
    json.dump(identity(), sys.stdout, sort_keys=True)
    return 0
  if not args.model or not args.hydrogen_positions:
    parser.error("--model and --hydrogen-positions are required")
  if args.memory_limit_mb < 0:
    parser.error("--memory-limit-mb must not be negative")
  if args.memory_limit_mb > 0:
    limit_memory(args.memory_limit_mb)

  try:
    result = compute(args)
  except NoValue as no_value:
    result = {"status": "no_value", "reason": no_value.reason, "detail": no_value.detail,
              "values": None, "unavailable": None, "parameters": None, "seconds": 0}
    result.update(identity())
  except MemoryError:
    log("stopped: the run needed more than --memory-limit-mb %d MiB" % args.memory_limit_mb)
    return EXIT_MEMORY_LIMIT
  # The script's own peak, or Reduce's or Probe's when theirs was higher.
  peak_kib = max(resource.getrusage(resource.RUSAGE_SELF).ru_maxrss,
                 resource.getrusage(resource.RUSAGE_CHILDREN).ru_maxrss)
  result["peak_rss_mb"] = round(peak_kib / 1024.0, 1)
  json.dump(result, sys.stdout, sort_keys=True)
  return 0


if __name__ == "__main__":
  sys.exit(main(sys.argv[1:]))
