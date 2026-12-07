"""Makes the MolProbity tools in /opt/molprobity visible to the conda cctbx-base install.

Run once at image build time (backend/mmtbx/Dockerfile), as root, after /opt/molprobity is in
place. cctbx-base ships no Reduce, no Probe and no reference data, and mmtbx finds each one in a
fixed place:
  - `molprobity.reduce` on PATH, used only when libtbx.env.has_module("reduce");
  - libtbx.env.under_build("probe/exe/probe"), used only when has_module("probe");
  - find_in_repositories("chem_data/rotarama_data") for the Top8000 grids;
  - a monomer-library server, which rotalyze always builds although it only evaluates rotamers:
    GeoStd's list and rna_dna files at chem_data/geostd are enough for it.
has_module() reads libtbx.env.module_dist_paths from the pickled environment
($PREFIX/share/cctbx/libtbx_env), so both names are added there. A fresh interpreter then checks
every step; any mismatch fails the build.
"""
from __future__ import absolute_import, division, print_function

import os
import subprocess
import sys

TOOLS_DIR = "/opt/molprobity"
REDUCE_WRAPPER = os.path.join(TOOLS_DIR, "bin", "molprobity.reduce")
PROBE = os.path.join(TOOLS_DIR, "bin", "probe")
ROTARAMA_DATA = os.path.join(TOOLS_DIR, "rotarama_data")
GEOSTD = os.path.join(TOOLS_DIR, "geostd")

CHECK = """
import os, shutil
import libtbx.load_env
import mmtbx.monomer_library.server
from mmtbx.rotamer import rotamer_eval
env = libtbx.env
assert env.has_module("reduce") and env.has_module("probe"), "Reduce and Probe are not registered"
assert os.access(env.under_build("probe/exe/probe"), os.X_OK), "probe is not executable"
assert shutil.which("molprobity.reduce"), "molprobity.reduce is not on PATH"
assert rotamer_eval.find_rotarama_data_dir(optional=True), "the Top8000 data are not found"
mmtbx.monomer_library.server.server()
"""


def fail(message):
  print("register_molprobity_tools.py: " + message, file=sys.stderr)
  sys.exit(1)


def link(target, path):
  if os.path.lexists(path):
    fail("%s already exists" % path)
  os.makedirs(os.path.dirname(path), exist_ok=True)
  os.symlink(target, path)


def main():
  for path in (REDUCE_WRAPPER, PROBE, ROTARAMA_DATA, GEOSTD):
    if not os.path.exists(path):
      fail("%s is missing" % path)

  import libtbx.load_env
  env = libtbx.env
  if not env.installed:
    fail("expected the installed (conda) libtbx environment")

  link(REDUCE_WRAPPER, os.path.join(sys.prefix, "bin", "molprobity.reduce"))
  link(PROBE, str(env.under_build(os.path.join("probe", "exe", "probe"))))
  link(ROTARAMA_DATA, os.path.join(sys.prefix, "chem_data", "rotarama_data"))
  link(GEOSTD, os.path.join(sys.prefix, "chem_data", "geostd"))
  for name in ("reduce", "probe"):
    if name in env.module_dist_paths:
      fail("module %s is already registered" % name)
    env.module_dist_paths[name] = env.as_relocatable_path(TOOLS_DIR)
  env.pickle()

  if subprocess.run([sys.executable, "-c", CHECK]).returncode != 0:
    fail("the check from a fresh interpreter failed")


if __name__ == "__main__":
  main()
