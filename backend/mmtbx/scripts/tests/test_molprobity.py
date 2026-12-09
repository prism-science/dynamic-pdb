"""Tests of molprobity.py, run inside the mmtbx job image:
  python -m unittest discover -s /app/mmtbx/tests -v

Each test runs the script as the job does: a subprocess whose one JSON object is the result.
data/4qo4.pdb is PDB entry 4QO4 (wwPDB, CC0) without its hydrogens: 845 atoms, the rare ligand
35S, and a wwPDB clashscore of 16.02. The Ensemble tests build their members from it, and from
synthetic.py's helix.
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

  def hierarchy_4qo4(self, selection="all"):
    """4QO4's hierarchy, or the part of it selection names."""
    import iotbx.pdb
    hierarchy = iotbx.pdb.input(file_name=FIXTURE_4QO4).construct_hierarchy()
    return hierarchy.select(hierarchy.atom_selection_cache().selection(selection))

  def helix_hierarchy(self):
    """synthetic.py's helix, an ALA backbone without side chains."""
    import iotbx.pdb
    return iotbx.pdb.input(source_info=None, lines=synthetic.pdb_text([synthetic.helix_atoms()])).construct_hierarchy()

  def write_models(self, name, members, occupancy):
    """Writes members (hierarchies of one model each) to one PDB file in 4QO4's cell, every atom at
    occupancy: one MODEL record per member, numbered from 1, when there are several."""
    import iotbx.pdb
    import iotbx.pdb.hierarchy
    from scitbx.array_family import flex
    root = iotbx.pdb.hierarchy.root()
    for number, member in enumerate(members, start=1):
      model = member.models()[0].detached_copy()
      model.id = str(number) if len(members) > 1 else ""
      root.append_model(model)
    atoms = root.atoms()
    atoms.set_occ(flex.double(atoms.size(), occupancy))
    symmetry = iotbx.pdb.input(file_name=FIXTURE_4QO4).crystal_symmetry()
    return self.write(name, root.as_pdb_string(crystal_symmetry=symmetry))

  def test_should_give_the_members_means_with_equal_weights_and_each_members_values_when_an_ensemble_is_scored_per_member(self):
    # given: a 2-member Ensemble as Ensemble refinement writes one, each member at occupancy 1/2,
    # whose members differ (the second lacks residues 18-40); and each member alone at occupancy 1
    members = [self.hierarchy_4qo4(), self.hierarchy_4qo4("not resseq 18:40")]
    ensemble = self.write_models("ensemble.pdb", members, 0.5)
    alone = [self.write_models("member%d.pdb" % number, [member], 1.0)
             for number, member in enumerate(members, start=1)]

    # when
    result = self.run_script(ensemble, "--hydrogen-positions", "electron", "--per-member")
    singles = [self.run_script(model, "--hydrogen-positions", "electron") for model in alone]

    # then: each member's values are its own run's, keyed by its PDB model number
    self.assertEqual("ok", result["status"], result)
    self.assertEqual(["1", "2"], sorted(result["members"]))
    for number, single in zip(("1", "2"), singles):
      member = result["members"][number]
      self.assertEqual(single["values"], member["values"])
      self.assertEqual({}, member["unavailable"])
      self.assertEqual(0.5, member["occupancy_in_file"])
      self.assertEqual(single["parameters"]["counts"]["probe_atoms"], member["counts"]["probe_atoms"])
    clashscores = [single["values"]["clashscore"] for single in singles]
    scores = [single["values"]["molprobity_score"] for single in singles]
    self.assertNotEqual(clashscores[0], clashscores[1], "the members must differ for the mean to mean anything")

    # then: the model's values are the means with equal weights, and the spread is the members'
    self.assertAlmostEqual(sum(clashscores) / 2, result["values"]["clashscore"], places=9)
    self.assertAlmostEqual(sum(scores) / 2, result["values"]["molprobity_score"], places=9)
    self.assertEqual({}, result["unavailable"])
    spread = result["spread"]["clashscore"]
    self.assertEqual(2, spread["n"])
    self.assertAlmostEqual(abs(clashscores[0] - clashscores[1]) / 2, spread["sd"], places=9,
                           msg="population SD: half the difference of two values")
    self.assertEqual(min(clashscores), spread["min"])
    self.assertEqual(max(clashscores), spread["max"])
    self.assertEqual({"clashscore", "molprobity_score"}, set(result["spread"]))

    # then: the run's parameters say how the values were combined
    self.assertEqual({
      "members": 2,
      "aggregation": "mean over 2 members, equal weights",
      "member_occupancy": molprobity.MEMBER_OCCUPANCY_RULE,
      "spread": molprobity.SPREAD_RULE,
    }, result["parameters"]["ensemble"])
    self.assertEqual(845 + members[1].atoms_size(), result["parameters"]["counts"]["atoms"])

  def test_should_say_why_an_ensemble_lacks_a_value_when_its_members_lack_it(self):
    cases = {
      # no member has side chains: the model lacks the score for that reason
      molprobity.UNAVAILABLE_NO_ROTAMER_RESIDUES: [self.helix_hierarchy(), self.helix_hierarchy()],
      # one member has a score, the other none: no mean over some of the members
      molprobity.UNAVAILABLE_MEMBER_VALUES_MISSING: [self.hierarchy_4qo4("resseq 18:40"), self.helix_hierarchy()],
    }
    for reason, members in cases.items():
      with self.subTest(reason):
        # given
        model = self.write_models("ensemble.pdb", members, 0.5)

        # when
        result = self.run_script(model, "--hydrogen-positions", "electron", "--per-member")

        # then: the clashscore is the members' mean, the score is missing for the reason
        self.assertEqual("ok", result["status"], result)
        self.assertIsNotNone(result["values"]["clashscore"])
        self.assertIsNone(result["values"]["molprobity_score"])
        self.assertEqual(reason, result["unavailable"]["molprobity_score"])
        self.assertEqual({"clashscore"}, set(result["spread"]))

  def test_should_score_members_at_occupancy_1_when_the_file_writes_them_at_0(self):
    # given: the same 2-member Ensemble at 1/2, and at 0.00 as a PDB file writes 1/N above 200 members
    members = [self.helix_hierarchy(), self.helix_hierarchy()]
    at_half = self.write_models("half.pdb", members, 0.5)
    at_zero = self.write_models("zero.pdb", members, 0.0)

    # when
    half = self.run_script(at_half, "--hydrogen-positions", "electron", "--per-member")
    zero = self.run_script(at_zero, "--hydrogen-positions", "electron", "--per-member")

    # then
    self.assertEqual("ok", zero["status"], zero)
    self.assertEqual(half["values"], zero["values"])
    self.assertEqual(half["unavailable"], zero["unavailable"])
    self.assertEqual([0.0, 0.0], [member["occupancy_in_file"] for member in zero["members"].values()])

  def test_should_refuse_an_ensemble_whose_model_records_are_not_model_numbers(self):
    import iotbx.pdb.hierarchy
    for number in ("x", "01", "0"):
      with self.subTest(number):
        # given: two members, the second numbered `number`
        root = iotbx.pdb.hierarchy.root()
        for model_id in ("1", number):
          model = self.helix_hierarchy().models()[0].detached_copy()
          model.id = model_id
          root.append_model(model)

        # when
        with self.assertRaises(molprobity.NoValue) as raised:
          molprobity.member_hierarchies(root)

        # then
        self.assertEqual(molprobity.REASON_MODEL_FILE_UNREADABLE, raised.exception.reason)

  def test_should_give_no_value_with_a_reason_when_an_ensemble_cannot_be_scored_per_member(self):
    one_atom_apart = synthetic.helix_atoms()
    one_atom_apart[0] = one_atom_apart[0]._replace(occupancy=0.25)
    cases = {
      # the members are not MODEL records (an Ensemble stored as altloc letters)
      molprobity.REASON_ENSEMBLE_WITHOUT_MODEL_RECORDS: self.write_models("single.pdb", [self.hierarchy_4qo4()], 1.0),
      molprobity.REASON_MEMBER_OCCUPANCY_MIXED: self.write("mixed.pdb", synthetic.pdb_text(
        [synthetic.helix_atoms(), one_atom_apart], occupancy=0.5)),
    }
    for reason, model in cases.items():
      with self.subTest(reason):
        # when
        result = self.run_script(model, "--hydrogen-positions", "electron", "--per-member")

        # then
        self.assertEqual("no_value", result["status"], result)
        self.assertEqual(reason, result["reason"])
        self.assertIsNone(result["values"])
        self.assertNotIn("members", result)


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
