"""Tests of model_rscc.py, run inside the mmtbx job image:
  python -m unittest discover -s /app/mmtbx/tests -v

Each test writes synthetic files (synthetic.py) and runs the script as the job does: a
subprocess whose one JSON object is the result.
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
import model_rscc  # noqa: E402
import synthetic  # noqa: E402

SCRIPT = os.path.join(os.path.dirname(HERE), "model_rscc.py")

# The residue the per-residue tests move off the density.
MOVED_RESIDUE = 6


def residue_key(residue):
  """A per-residue row's key fields: chain, residue number, insertion code, names, altlocs."""
  return (residue["chain"], residue["resseq"], residue["icode"], residue["resnames"], residue["altlocs"])


class ModelRSCCTest(unittest.TestCase):

  def setUp(self):
    self.dir = tempfile.mkdtemp(prefix="model-rscc-test-")
    self.addCleanup(shutil.rmtree, self.dir)

  def write(self, name, text):
    with open(os.path.join(self.dir, name), "w") as handle:
      handle.write(text)
    return name

  def score(self, model_text, data_text, *extra):
    """The script's result; its stderr is kept as self.stderr."""
    model = self.write("model.cif", model_text)
    data = self.write("structure_factors.cif", data_text)
    completed = subprocess.run(
      [sys.executable, SCRIPT, "--model", model, "--data", data] + list(extra),
      cwd=self.dir, stdout=subprocess.PIPE, stderr=subprocess.PIPE, universal_newlines=True)
    self.assertEqual(0, completed.returncode, completed.stderr)
    self.stderr = completed.stderr
    return json.loads(completed.stdout)

  def assert_ok(self, result):
    self.assertEqual("ok", result["status"], result)
    return result["value"]

  def data_used(self, kind):
    """parameters.data of the helix scored against its own data in the column sets kind (a
    synthetic.COLUMN_SETS name or a tuple of them), with its labels split into columns."""
    members = [synthetic.helix_atoms()]
    result = self.score(synthetic.model_cif(members),
                        synthetic.structure_factors_cif([("r0testsf", members)], kind=kind))
    self.assertGreater(self.assert_ok(result), 0.95)
    data = result["parameters"]["data"]
    data["columns"] = data["labels"].split(",")
    return data

  def assert_tie_settled(self, settled):
    self.assertEqual(settled, "tie at mmtbx's top score" in self.stderr, self.stderr)

  def altloc_data(self):
    """Structure factors of the altloc model at TRUE_OCCUPANCIES (A 0.7, B 0.3)."""
    return synthetic.structure_factors_cif(
      [("r0testsf", [synthetic.altloc_atoms(synthetic.TRUE_OCCUPANCIES)])])

  def altloc_value(self, occupancies, data):
    """The value of the altloc model with occupancies ((altloc, occupancy) pairs) against data."""
    return self.assert_ok(self.score(synthetic.model_cif([synthetic.altloc_atoms(occupancies)]), data))

  def test_should_give_a_value_near_one_with_its_parameters_when_the_data_are_the_models_own(self):
    # given
    members = [synthetic.helix_atoms()]

    # when
    result = self.score(synthetic.model_cif(members),
                        synthetic.structure_factors_cif([("r0testsf", members)]))

    # then
    self.assertGreater(self.assert_ok(result), 0.99)
    parameters = result["parameters"]
    self.assertEqual("CC_mask", parameters["metric"])
    self.assertEqual("2mFo-DFc", parameters["map_type"])
    self.assertGreater(parameters["mask"]["point_count"], 0)
    self.assertAlmostEqual(2.0, parameters["resolution"]["d_min"], places=1)
    self.assertEqual(synthetic.RESIDUES * len(synthetic.BACKBONE), parameters["atoms"]["included"])
    self.assertEqual(parameters["atoms"]["included"], parameters["atoms"]["protein"])
    self.assertEqual(0, parameters["atoms"]["waters"])
    self.assertEqual(0, parameters["atoms"]["ligands"])
    self.assertEqual("amplitudes", parameters["data"]["kind"])
    self.assertTrue(parameters["reflections"]["free_flags"])
    self.assertEqual("cctbx", result["software"]["name"])

  def test_should_score_a_shifted_model_lower_when_its_atoms_are_off_the_density(self):
    # given
    members = [synthetic.helix_atoms()]
    data = synthetic.structure_factors_cif([("r0testsf", members)])
    shifted = [synthetic.helix_atoms(shift=(0.9, -0.6, 0.4))]

    # when
    exact = self.assert_ok(self.score(synthetic.model_cif(members), data))
    off = self.assert_ok(self.score(synthetic.model_cif(shifted), data))

    # then
    self.assertLess(off, exact - 0.05)

  def test_should_score_an_ensemble_as_one_model_when_the_file_has_several_members(self):
    # given
    members = [synthetic.helix_atoms(), synthetic.helix_atoms(shift=(0.4, 0.3, -0.2))]

    # when
    result = self.score(synthetic.model_cif(members, occupancy=0.5),
                        synthetic.structure_factors_cif([("r0testsf", members)]))

    # then
    self.assertGreater(self.assert_ok(result), 0.95)
    self.assertEqual(2, result["parameters"]["ensemble"]["members"])
    self.assertEqual(2, result["parameters"]["atoms"]["models_in_file"])

  def test_should_score_the_true_occupancies_highest_when_the_model_has_altlocs(self):
    # given
    data = self.altloc_data()
    equal_occupancies = (("A", 0.5), ("B", 0.5))
    swapped_occupancies = (("A", 0.3), ("B", 0.7))

    # when
    true_value = self.altloc_value(synthetic.TRUE_OCCUPANCIES, data)
    equal_value = self.altloc_value(equal_occupancies, data)
    swapped_value = self.altloc_value(swapped_occupancies, data)

    # then
    # The further the occupancies are from the data's, the lower the value. The margins are below
    # the measured gaps (true 0.9998, equal 0.9949, swapped 0.982) and far above the value's
    # rounding (0.0001). A model that loses a conformer scores about 0.991 against these data.
    self.assertGreater(true_value, 0.999)
    self.assertLess(swapped_value, true_value - 0.01)
    self.assertLess(equal_value, true_value - 0.003)
    self.assertLess(swapped_value, equal_value - 0.005)

  def test_should_score_one_conformer_lower_than_both_when_the_data_hold_both(self):
    # given
    data = self.altloc_data()
    a_only_occupancies = (("A", 1.0),)

    # when
    true_value = self.altloc_value(synthetic.TRUE_OCCUPANCIES, data)
    a_only_value = self.altloc_value(a_only_occupancies, data)

    # then
    # The margin is below the measured gap (0.009).
    self.assertLess(a_only_value, true_value - 0.005)

  def test_should_keep_every_conformers_atoms_at_their_occupancies_when_the_structure_is_built(self):
    # given
    atoms = synthetic.altloc_atoms(synthetic.TRUE_OCCUPANCIES)
    path = os.path.join(self.dir, self.write("model.cif", synthetic.model_cif([atoms])))
    pdb_input, hierarchy = model_rscc.read_model(path)

    # when
    structure = model_rscc.structure_of(hierarchy, pdb_input.crystal_symmetry(), 2.0)

    # then
    self.assertEqual([1.0 if atom.occupancy is None else atom.occupancy for atom in atoms],
                     [round(scatterer.occupancy, 2) for scatterer in structure.scatterers()])

  def test_should_count_every_conformers_atoms_when_the_model_has_altlocs(self):
    # given
    atoms = synthetic.altloc_atoms(synthetic.TRUE_OCCUPANCIES)
    altloc_count = sum(1 for atom in atoms if atom.altloc)
    self.assertEqual(len(synthetic.ALTLOC_RESIDUES) * 2 * 2, altloc_count, "CB and OG in A and B")

    # when
    result = self.score(synthetic.model_cif([atoms]),
                        synthetic.structure_factors_cif([("r0testsf", [atoms])]))

    # then
    self.assert_ok(result)
    counts = result["parameters"]["atoms"]
    self.assertEqual(altloc_count, counts["with_altloc"])
    self.assertEqual(len(atoms), counts["included"])
    self.assertEqual(counts["included"], counts["protein"])
    self.assertEqual(model_rscc.ATOM_RULE, counts["rule"])

  def test_should_use_french_wilson_amplitudes_when_the_data_are_intensities_only(self):
    # when
    data = self.data_used("intensities")

    # then
    self.assertIn("_refln.intensity_meas", data["columns"])
    self.assertEqual("intensities", data["kind"])
    self.assertTrue(data["french_wilson"])
    self.assert_tie_settled(False)

  def test_should_use_the_merged_array_when_it_ties_with_an_anomalous_one(self):
    cases = [
      # name, column sets in file order, the column used, its kind
      ("merged and anomalous amplitudes, as 3GAH",
       ("amplitudes", "anomalous_amplitudes"), "_refln.F_meas_au", "amplitudes"),
      ("anomalous intensities before merged ones",
       ("anomalous_intensities", "intensities"), "_refln.intensity_meas", "intensities"),
      ("merged and anomalous amplitudes and intensities and anomalous differences, as 6ONG",
       ("amplitudes", "intensities", "anomalous_intensities", "anomalous_amplitudes",
        "anomalous_differences"), "_refln.intensity_meas", "intensities"),
    ]
    for name, kind, column, data_kind in cases:
      with self.subTest(name):
        # when
        data = self.data_used(kind)

        # then
        self.assertIn(column, data["columns"])
        self.assertEqual(data_kind, data["kind"])
        self.assert_tie_settled(True)

  def test_should_use_wwpdbs_standard_column_when_several_merged_arrays_tie(self):
    # given: merged intensities in F_squared_meas before the same in intensity_meas

    # when
    data = self.data_used(("squared_amplitudes", "intensities"))

    # then
    self.assertIn("_refln.intensity_meas", data["columns"])
    self.assert_tie_settled(True)

  def test_should_never_use_anomalous_differences_when_they_would_tie_or_win(self):
    cases = [
      # name, column sets in file order, the column used
      ("anomalous amplitudes, no merged ones", ("anomalous_amplitudes", "anomalous_differences"),
       "_refln.pdbx_F_plus"),
      ("merged amplitudes", ("anomalous_differences", "amplitudes"), "_refln.F_meas_au"),
    ]
    for name, kind, column in cases:
      with self.subTest(name):
        # when
        data = self.data_used(kind)

        # then
        self.assertIn(column, data["columns"])
        self.assertNotIn("_refln.pdbx_anom_difference", data["columns"])
        self.assert_tie_settled(False)

  def test_should_keep_mmtbxs_own_choice_when_one_array_scores_highest(self):
    cases = [
      # name, column sets in file order, the column mmtbx chooses
      ("merged amplitudes and intensities", ("amplitudes", "intensities"), "_refln.intensity_meas"),
      ("merged amplitudes and anomalous intensities", ("amplitudes", "anomalous_intensities"),
       "_refln.pdbx_I_plus"),
    ]
    for name, kind, column in cases:
      with self.subTest(name):
        # when
        data = self.data_used(kind)

        # then
        self.assertIn(column, data["columns"])
        self.assert_tie_settled(False)

  def test_should_read_only_the_first_data_block_when_the_file_has_several(self):
    # given
    members = [synthetic.helix_atoms()]
    other = [synthetic.helix_atoms(shift=(2.0, 1.0, 0.0))]
    one_block = synthetic.structure_factors_cif([("r0testsf", members)])
    two_blocks = synthetic.structure_factors_cif([("r0testsf", members), ("r0testAsf", other)])

    # when
    alone = self.score(synthetic.model_cif(members), one_block)
    first = self.score(synthetic.model_cif(members), two_blocks)

    # then
    self.assertAlmostEqual(self.assert_ok(alone), self.assert_ok(first), places=6)
    self.assertEqual("r0testsf", first["parameters"]["data"]["block"])
    self.assertEqual(2, first["parameters"]["data"]["blocks_in_file"])

  def test_should_give_the_same_value_with_or_without_hydrogens_when_the_model_carries_them(self):
    # given
    members = [synthetic.helix_atoms()]
    data = synthetic.structure_factors_cif([("r0testsf", members)])

    # when
    without = self.score(synthetic.model_cif(members), data)
    with_hydrogens = self.score(synthetic.model_cif([synthetic.helix_atoms(hydrogens=True)]), data)

    # then
    self.assertAlmostEqual(self.assert_ok(without), self.assert_ok(with_hydrogens), places=6)
    self.assertEqual(synthetic.RESIDUES, with_hydrogens["parameters"]["atoms"]["hydrogens_removed"])
    self.assertEqual(without["parameters"]["atoms"]["included"], with_hydrogens["parameters"]["atoms"]["included"])

  def test_should_give_no_value_with_a_reason_when_the_files_cannot_give_one(self):
    # given
    members = [synthetic.helix_atoms()]
    data = synthetic.structure_factors_cif([("r0testsf", members)])
    hydrogens_only = [[atom for atom in synthetic.helix_atoms(hydrogens=True) if atom[2] == "H"]]
    status_only = "\n".join(line.rsplit(" ", 2)[0] if line.startswith("1 1 1 ") else line
                            for line in data.splitlines()
                            if line not in ("_refln.F_meas_au", "_refln.F_meas_sigma_au")) + "\n"
    cases = [
      ("no_atoms", synthetic.model_cif(hydrogens_only), data),
      ("no_usable_data", synthetic.model_cif(members), status_only),
      ("data_file_unreadable", synthetic.model_cif(members), "this is not a CIF file {\n"),
    ]
    for reason, model_text, data_text in cases:
      with self.subTest(reason=reason):
        # when
        result = self.score(model_text, data_text)

        # then
        self.assertEqual("no_value", result["status"], result)
        self.assertEqual(reason, result["reason"])
        self.assertNotIn("value", result)
        self.assertNotIn("per_residue", result)

  def test_should_print_only_the_software_and_the_script_when_asked_for_its_version(self):
    # when
    completed = subprocess.run([sys.executable, SCRIPT, "--version"], stdout=subprocess.PIPE,
                               stderr=subprocess.PIPE, universal_newlines=True)

    # then
    self.assertEqual(0, completed.returncode, completed.stderr)
    identity = json.loads(completed.stdout)
    self.assertEqual({"software", "script"}, set(identity))
    self.assertEqual("cctbx", identity["software"]["name"])
    self.assertEqual(64, len(identity["script"]["sha256"]))

  def test_should_give_one_rscc_per_residue_with_its_method_when_the_model_has_one_member(self):
    # given
    members = [synthetic.helix_atoms()]

    # when
    result = self.score(synthetic.model_cif(members),
                        synthetic.structure_factors_cif([("r0testsf", members)]))

    # then
    self.assert_ok(result)
    residues = result["per_residue"]["residues"]
    self.assertEqual([("A", number, "", ["ALA"], []) for number in range(1, synthetic.RESIDUES + 1)],
                     [residue_key(residue) for residue in residues])
    for residue in residues:
      self.assertGreater(residue["rscc"], 0.9, residue)
    self.assertIsNone(result["per_residue"]["per_member"])
    method = result["parameters"]["per_residue"]
    self.assertEqual("mmtbx.maps.correlation.from_map_map_atoms", method["method"])
    self.assertAlmostEqual(model_rscc.eds_atom_radius(result["parameters"]["resolution"]["d_min"]),
                           method["mask"]["radius_angstrom"], places=3)
    self.assertEqual(1, method["pooling"]["members"])
    self.assertIsNone(method["per_member"])
    self.assertEqual(synthetic.RESIDUES, method["residues"])
    for field in ("map", "model_density", "residue"):
      self.assertTrue(method[field].strip(), field)
    self.assertTrue(method["mask"]["rule"].strip())
    self.assertTrue(method["pooling"]["rule"].strip())

  def test_should_score_a_moved_residue_lower_than_the_rest_when_only_it_is_off_the_density(self):
    # given
    members = [synthetic.helix_atoms()]
    data = synthetic.structure_factors_cif([("r0testsf", members)])
    moved = [[atom._replace(x=atom.x + 1.0, y=atom.y - 0.8, z=atom.z + 0.6) if atom.residue == MOVED_RESIDUE
              else atom for atom in synthetic.helix_atoms()]]

    # when
    result = self.score(synthetic.model_cif(moved), data)

    # then
    self.assert_ok(result)
    values = {residue["resseq"]: residue["rscc"] for residue in result["per_residue"]["residues"]}
    others = [value for number, value in values.items() if number != MOVED_RESIDUE]
    # The margin is below the measured gap (moved 0.53, lowest other 0.66: the moved residue's
    # neighbours share its map's phases).
    self.assertLess(values[MOVED_RESIDUE], min(others) - 0.05, values)

  def test_should_score_a_residues_altloc_conformers_together_when_it_has_altlocs(self):
    # given
    atoms = synthetic.altloc_atoms(synthetic.TRUE_OCCUPANCIES)

    # when
    result = self.score(synthetic.model_cif([atoms]), self.altloc_data())

    # then
    self.assert_ok(result)
    keys = [residue_key(residue) for residue in result["per_residue"]["residues"]]
    self.assertEqual(
      [("A", number, "", ["SER"], ["A", "B"]) if number in synthetic.ALTLOC_RESIDUES
       else ("A", number, "", ["ALA"], []) for number in range(1, synthetic.RESIDUES + 1)],
      keys)

  def test_should_pool_an_ensembles_members_and_list_each_members_values_when_the_file_has_several(self):
    # given
    members = [synthetic.helix_atoms(), synthetic.helix_atoms(shift=(0.4, 0.3, -0.2))]

    # when
    result = self.score(synthetic.model_cif(members, occupancy=0.5),
                        synthetic.structure_factors_cif([("r0testsf", members)]))

    # then
    self.assert_ok(result)
    expected_keys = [("A", number, "", ["ALA"], []) for number in range(1, synthetic.RESIDUES + 1)]
    pooled = result["per_residue"]["residues"]
    self.assertEqual(expected_keys, [residue_key(residue) for residue in pooled])
    for residue in pooled:
      self.assertGreater(residue["rscc"], 0.9, residue)
    per_member = result["per_residue"]["per_member"]
    self.assertEqual([1, 2], [member["model"] for member in per_member])
    for member in per_member:
      self.assertEqual(expected_keys, [residue_key(residue) for residue in member["residues"]])
    method = result["parameters"]["per_residue"]
    self.assertEqual(2, method["pooling"]["members"])
    for field in ("occupancy_rule", "model_density", "mask"):
      self.assertTrue(method["per_member"][field].strip(), field)

  def test_should_change_a_members_values_when_another_member_moves_because_the_map_is_shared(self):
    # given
    still = synthetic.helix_atoms()
    data = synthetic.structure_factors_cif(
      [("r0testsf", [still, synthetic.helix_atoms(shift=(0.4, 0.3, -0.2))])])
    near = [still, synthetic.helix_atoms(shift=(0.4, 0.3, -0.2))]
    far = [still, synthetic.helix_atoms(shift=(1.6, -1.2, 0.9))]

    # when
    with_near = self.score(synthetic.model_cif(near, occupancy=0.5), data)
    with_far = self.score(synthetic.model_cif(far, occupancy=0.5), data)

    # then
    self.assert_ok(with_near)
    self.assert_ok(with_far)
    first_near = [residue["rscc"] for residue in with_near["per_residue"]["per_member"][0]["residues"]]
    first_far = [residue["rscc"] for residue in with_far["per_residue"]["per_member"][0]["residues"]]
    # Member 1 is the same in both files; only the shared 2mFo-DFc map differs. The margin is
    # below the measured largest change (0.13).
    self.assertGreater(max(abs(a - b) for a, b in zip(first_near, first_far)), 0.05,
                       (first_near, first_far))

  def test_should_rescale_a_members_occupancies_so_its_single_conformer_atoms_sit_at_one(self):
    cases = [
      # name, member occupancy, altloc occupancies, the occupancies after rescaling (backbone
      # first, then each altloc residue's CB and OG in A and B)
      ("a member of two, with altlocs", 0.5, (("A", 0.35), ("B", 0.15)), (1.0, 0.7, 0.3)),
      ("a member at full occupancy", 1.0, (("A", 0.6), ("B", 0.4)), (1.0, 0.6, 0.4)),
    ]
    for name, occupancy, altloc_occupancies, expected in cases:
      with self.subTest(name):
        # given
        import iotbx.pdb
        member = iotbx.pdb.input(
          source_info=None,
          lines=synthetic.pdb_text([synthetic.altloc_atoms(altloc_occupancies)], occupancy),
        ).construct_hierarchy()

        # when
        rescaled = model_rscc.member_at_full_occupancy(member)

        # then
        by_altloc = {"": expected[0], "A": expected[1], "B": expected[2]}
        self.assertEqual(sorted(by_altloc), sorted({atom.parent().altloc for atom in rescaled.atoms()}))
        self.assertEqual([by_altloc[atom.parent().altloc] for atom in rescaled.atoms()],
                         [round(atom.occ, 3) for atom in rescaled.atoms()])

  def test_should_list_no_values_for_a_member_when_none_of_its_atoms_is_occupied(self):
    # given
    occupied = synthetic.helix_atoms()
    empty = [atom._replace(occupancy=0.0) for atom in synthetic.helix_atoms(shift=(0.4, 0.3, -0.2))]

    # when
    result = self.score(synthetic.model_cif([occupied, empty]),
                        synthetic.structure_factors_cif([("r0testsf", [occupied])]))

    # then
    self.assert_ok(result)
    per_member = result["per_residue"]["per_member"]
    self.assertEqual([1, 2], [member["model"] for member in per_member])
    self.assertEqual(synthetic.RESIDUES, len(per_member[0]["residues"]))
    self.assertEqual([], per_member[1]["residues"])
    self.assertEqual(synthetic.RESIDUES, len(result["per_residue"]["residues"]))


def amplitude_array(column):
  """Merged amplitudes with sigmas in column, as the CIF reader labels them."""
  from cctbx import miller
  amplitudes = synthetic.calculated_amplitudes([synthetic.helix_atoms()], 2.0)
  return (amplitudes.customized_copy(sigmas=amplitudes.data() * 0.02 + 0.1)
          .set_observation_type_xray_amplitude()
          .set_info(miller.array_info(labels=["r0testsf", column, column + "_sigma"])))


class DataArrayRulesTest(unittest.TestCase):

  def test_should_give_no_value_listing_the_tied_arrays_when_no_single_merged_one_is_left(self):
    # given: two merged amplitude arrays that tie, neither in wwPDB's standard column
    arrays = [amplitude_array("_refln.pdbx_F_first"), amplitude_array("_refln.pdbx_F_second")]

    # when
    error = raised_by(model_rscc.tied_data_labels, arrays, True)

    # then
    self.assertIsInstance(error, model_rscc.NoValue)
    self.assertEqual(model_rscc.REASON_NO_USABLE_DATA, error.reason)
    self.assertIn("_refln.pdbx_F_first", error.detail)
    self.assertIn("_refln.pdbx_F_second", error.detail)

  def test_should_count_only_measured_columns_as_data(self):
    cases = {
      "_refln.F_meas_au": True,
      "_refln.pdbx_F_plus": True,
      "_refln.pdbx_anom_difference": False,
      "_refln.F_calc": False,
      "_refln.F_calc_au": False,
      "_refln.F-calc": False,
      "_refln.Fcalc": False,
    }
    for column, measured in cases.items():
      with self.subTest(column):
        # when
        result = model_rscc.is_measured(amplitude_array(column))

        # then
        self.assertEqual(measured, result)


class MemoryLimitTest(unittest.TestCase):
  """The --memory-limit-mb cap shows as MemoryError wherever the run hits it. These tests raise
  it in the script's own process, without a cap, so the test process keeps its memory."""

  def setUp(self):
    self.dir = tempfile.mkdtemp(prefix="model-rscc-memory-test-")
    self.addCleanup(shutil.rmtree, self.dir)
    members = [synthetic.helix_atoms()]
    self.model = os.path.join(self.dir, "model.cif")
    self.data = os.path.join(self.dir, "structure_factors.cif")
    with open(self.model, "w") as handle:
      handle.write(synthetic.model_cif(members))
    with open(self.data, "w") as handle:
      handle.write(synthetic.structure_factors_cif([("r0testsf", members)]))

  def test_should_exit_with_the_memory_limit_code_when_reading_a_file_runs_out_of_memory(self):
    cases = {
      "model": "iotbx.pdb.input",
      "structure factors": "iotbx.cif.reader",
    }
    for name, reader in cases.items():
      with self.subTest(name):
        # given
        stdout, stderr = io.StringIO(), io.StringIO()

        # when
        with mock.patch(reader, side_effect=MemoryError), \
            contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
          code = model_rscc.main(["--model", self.model, "--data", self.data])

        # then
        self.assertEqual(model_rscc.EXIT_MEMORY_LIMIT, code)
        self.assertEqual("", stdout.getvalue(), "no result is printed")

  def test_should_pass_memory_errors_on_and_turn_other_errors_into_no_value_when_a_block_is_read(self):
    # given
    memory_error_reader, bad_block_reader = mock.Mock(), mock.Mock()
    memory_error_reader.as_miller_arrays.side_effect = MemoryError
    bad_block_reader.as_miller_arrays.side_effect = ValueError("bad loop")

    # when
    out_of_memory = raised_by(model_rscc.data_symmetry, memory_error_reader, "r0testsf")
    bad_block = raised_by(model_rscc.data_symmetry, bad_block_reader, "r0testsf")

    # then
    self.assertIsInstance(out_of_memory, MemoryError)
    self.assertIsInstance(bad_block, model_rscc.NoValue)
    self.assertEqual(model_rscc.REASON_DATA_FILE_UNREADABLE, bad_block.reason)


def raised_by(function, *arguments):
  """The exception function raises with arguments, or None when it returns."""
  try:
    function(*arguments)
  except BaseException as error:  # noqa: B036 (MemoryError is what one case expects)
    return error
  return None


if __name__ == "__main__":
  unittest.main()
