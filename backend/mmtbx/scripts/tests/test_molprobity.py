"""Tests of molprobity.py, run inside the mmtbx job image:
  python -m unittest discover -s /app/mmtbx/tests -v

Each test runs the script as the job does: a subprocess whose one JSON object is the result.
data/4qo4.pdb is PDB entry 4QO4 (wwPDB, CC0) without its hydrogens: 845 atoms, the rare ligand
35S, and a wwPDB clashscore of 16.02.
"""
from __future__ import absolute_import, division, print_function

import contextlib
import io
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.dirname(HERE))
import molprobity  # noqa: E402
import synthetic  # noqa: E402

SCRIPT = os.path.join(os.path.dirname(HERE), "molprobity.py")
FIXTURE_4QO4 = os.path.join(HERE, "data", "4qo4.pdb")


class MolProbityTest(unittest.TestCase):

  def setUp(self):
    self.dir = tempfile.mkdtemp(prefix="molprobity-test-")
    self.addCleanup(shutil.rmtree, self.dir)

  def write(self, name, text):
    with open(os.path.join(self.dir, name), "w") as handle:
      handle.write(text)
    return name

  def run_script(self, model, *extra):
    """Runs the script on model, a name in the test's directory, as the job does: in that
    directory, which it must not write to."""
    os.chmod(self.dir, 0o555)
    try:
      completed = subprocess.run(
        [sys.executable, SCRIPT, "--model", model] + list(extra),
        cwd=self.dir, stdout=subprocess.PIPE, stderr=subprocess.PIPE, universal_newlines=True)
    finally:
      os.chmod(self.dir, 0o755)
    self.assertEqual(0, completed.returncode, completed.stderr)
    return json.loads(completed.stdout)

  def score_4qo4(self, hydrogen_positions):
    shutil.copy(FIXTURE_4QO4, os.path.join(self.dir, "model.pdb"))
    return self.run_script("model.pdb", "--hydrogen-positions", hydrogen_positions)

  def test_should_give_wwpdbs_clashscore_and_the_molprobity_score_when_a_deposited_model_is_scored(self):
    # when
    result = self.score_4qo4("electron")

    # then: the values, with wwPDB's clashscore for this entry
    self.assertEqual("ok", result["status"], result)
    values = result["values"]
    self.assertAlmostEqual(16.02, values["clashscore"], places=2)
    self.assertAlmostEqual(2.38, values["molprobity_score"], places=2)
    self.assertAlmostEqual(6.02, values["rotamer_outliers_percent"], places=2)
    self.assertAlmostEqual(97.65, values["ramachandran_favored_percent"], places=2)
    self.assertEqual({}, result["unavailable"])

    # then: the software, the tools and what the values were computed with
    self.assertEqual("cctbx", result["software"]["name"])
    self.assertEqual("molprobity.py", result["script"]["name"])
    parameters = result["parameters"]
    self.assertEqual("electron", parameters["hydrogen_positions"])
    self.assertEqual(molprobity.EXISTING_HYDROGENS, parameters["existing_hydrogens"])
    with open(molprobity.TOOLS_MANIFEST) as handle:
      manifest = json.load(handle)
    for key in molprobity.TOOL_COMMITS:
      self.assertEqual(manifest[key], parameters["tools"][key])
    self.assertIn("reduce", parameters["tools"]["reduce_version"])
    self.assertIn("probe", parameters["tools"]["probe_version"])
    self.assertEqual({
      "atoms": 845, "hydrogen_atoms_in_file": 0, "probe_atoms": 1561, "clashes": 25,
      "rotamer_residues": 83, "rotamer_outliers": 5,
      "ramachandran_residues": 85, "ramachandran_favored": 83,
    }, parameters["counts"])
    self.assertEqual([], parameters["ligands_without_hydrogen_rules"], "35S is in Reduce's dictionary")
    self.assertEqual(64, len(parameters["model_sha256"]))
    self.assertGreater(result["peak_rss_mb"], 0)

  def test_should_record_nuclear_hydrogen_positions_when_a_neutron_model_is_scored(self):
    # when
    electron = self.score_4qo4("electron")
    nuclear = self.score_4qo4("nuclear")

    # then: Reduce's longer nuclear X-H bonds give more contacts
    self.assertEqual("nuclear", nuclear["parameters"]["hydrogen_positions"])
    self.assertGreater(nuclear["values"]["clashscore"], electron["values"]["clashscore"])

  def test_should_give_the_same_values_with_or_without_hydrogens_when_the_file_carries_them(self):
    # given: the same helix, once with a few hydrogens, as a partly hydrogenated file is
    without = self.write("without.cif", synthetic.model_cif([synthetic.helix_atoms()]))
    with_h = self.write("with.cif", synthetic.model_cif([synthetic.helix_atoms(hydrogens=True)]))

    # when
    plain = self.run_script(without, "--hydrogen-positions", "electron")
    carrying = self.run_script(with_h, "--hydrogen-positions", "electron")

    # then: Reduce rebuilt the hydrogens both times
    self.assertGreater(carrying["parameters"]["counts"]["hydrogen_atoms_in_file"], 0)
    self.assertEqual(plain["values"], carrying["values"])
    self.assertEqual(plain["parameters"]["counts"]["probe_atoms"],
                     carrying["parameters"]["counts"]["probe_atoms"])

  def test_should_give_a_clashscore_but_no_molprobity_score_when_the_model_has_no_side_chains(self):
    # given: an ALA backbone helix, without the CB atoms rotalyze scores
    model = self.write("model.cif", synthetic.model_cif([synthetic.helix_atoms()]))

    # when
    result = self.run_script(model, "--hydrogen-positions", "electron")

    # then
    self.assertEqual("ok", result["status"], result)
    self.assertIsNotNone(result["values"]["clashscore"])
    self.assertIsNone(result["values"]["rotamer_outliers_percent"])
    self.assertIsNone(result["values"]["molprobity_score"])
    self.assertEqual(molprobity.UNAVAILABLE_NO_ROTAMER_RESIDUES, result["unavailable"]["rotamer_outliers_percent"])
    self.assertEqual(molprobity.UNAVAILABLE_NO_ROTAMER_RESIDUES, result["unavailable"]["molprobity_score"])

  def test_should_give_no_value_with_a_reason_when_the_file_cannot_give_one(self):
    cases = {
      molprobity.REASON_MULTIPLE_MODELS: ("ensemble.pdb", synthetic.pdb_text(
        [synthetic.helix_atoms(), synthetic.helix_atoms(shift=(0.5, 0.0, 0.0))], occupancy=0.5)),
      molprobity.REASON_MODEL_FILE_UNREADABLE: ("broken.cif", "data_broken\nloop_\n_atom_site.id\n"),
      molprobity.REASON_NO_ATOMS: ("empty.pdb",
                                   "CRYST1   30.000   32.000   44.000  90.00  90.00  90.00 P 21 21 21\nEND\n"),
    }
    for reason, (name, text) in cases.items():
      with self.subTest(reason):
        # given
        model = self.write(name, text)

        # when
        result = self.run_script(model, "--hydrogen-positions", "electron")

        # then
        self.assertEqual("no_value", result["status"], result)
        self.assertEqual(reason, result["reason"])
        self.assertIsNone(result["values"])
        self.assertEqual("cctbx", result["software"]["name"])

  def test_should_print_only_the_software_and_the_script_when_asked_for_its_version(self):
    # when
    completed = subprocess.run([sys.executable, SCRIPT, "--version"], stdout=subprocess.PIPE,
                               stderr=subprocess.PIPE, universal_newlines=True)

    # then
    self.assertEqual(0, completed.returncode, completed.stderr)
    identity = json.loads(completed.stdout)
    self.assertEqual({"software", "script"}, set(identity))
    self.assertEqual("cctbx", identity["software"]["name"])
    self.assertEqual("molprobity.py", identity["script"]["name"])
    self.assertEqual(molprobity.file_sha256(SCRIPT), identity["script"]["sha256"])

  def test_should_refuse_to_run_when_the_model_or_the_hydrogen_positions_are_missing(self):
    for args in (["--model", "model.pdb"], ["--hydrogen-positions", "electron"]):
      with self.subTest(args):
        # when
        completed = subprocess.run([sys.executable, SCRIPT] + args, stdout=subprocess.PIPE,
                                   stderr=subprocess.PIPE, universal_newlines=True)

        # then
        self.assertEqual(2, completed.returncode)
        self.assertEqual("", completed.stdout)


class MolProbityMemoryLimitTest(unittest.TestCase):
  """The --memory-limit-mb cap shows as MemoryError wherever the run hits it. These tests raise
  it in the script's own process, without a cap, so the test process keeps its memory."""

  def test_should_exit_with_the_memory_limit_code_when_scoring_runs_out_of_memory(self):
    for target in ("iotbx.pdb.input", "molprobity.score"):
      with self.subTest(target):
        # given
        stdout, stderr = io.StringIO(), io.StringIO()

        # when
        with mock.patch(target, side_effect=MemoryError), \
            contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
          code = molprobity.main(["--model", FIXTURE_4QO4, "--hydrogen-positions", "electron"])

        # then
        self.assertEqual(molprobity.EXIT_MEMORY_LIMIT, code)
        self.assertEqual("", stdout.getvalue(), "no result is printed")


if __name__ == "__main__":
  unittest.main()
