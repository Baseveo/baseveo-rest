// Package pgcondition names Postgres SQLSTATE codes the way the PostgreSQL manual does
// (appendix "Error Codes"), so that API errors carry a name clients can match on rather than
// a five-character code.
package pgcondition

// conditionNames gives the name the PostgreSQL manual (appendix "Error Codes") documents for
// the SQLSTATEs the services commonly meet. Clients match on these names rather than on codes.
var conditionNames = map[string]string{
	"0A000": "feature_not_supported",
	"21000": "cardinality_violation",
	"22000": "data_exception",
	"22001": "string_data_right_truncation",
	"22003": "numeric_value_out_of_range",
	"22004": "null_value_not_allowed",
	"22007": "invalid_datetime_format",
	"22008": "datetime_field_overflow",
	"22012": "division_by_zero",
	"22021": "character_not_in_repertoire",
	"22023": "invalid_parameter_value",
	"22025": "invalid_escape_sequence",
	"2202E": "array_subscript_error",
	"22030": "duplicate_json_object_key_value",
	"22032": "invalid_json_text",
	"22P02": "invalid_text_representation",
	"22P05": "untranslatable_character",
	"23502": "not_null_violation",
	"23503": "foreign_key_violation",
	"23505": "unique_violation",
	"23514": "check_violation",
	"23P01": "exclusion_violation",
	"25001": "active_sql_transaction",
	"25P01": "no_active_sql_transaction",
	"25P02": "in_failed_sql_transaction",
	"2BP01": "dependent_objects_still_exist",
	"3F000": "invalid_schema_name",
	"40001": "serialization_failure",
	"40P01": "deadlock_detected",
	"42501": "insufficient_privilege",
	"42601": "syntax_error",
	"42602": "invalid_name",
	"42622": "name_too_long",
	"42701": "duplicate_column",
	"42702": "ambiguous_column",
	"42703": "undefined_column",
	"42704": "undefined_object",
	"42710": "duplicate_object",
	"42723": "duplicate_function",
	"42725": "ambiguous_function",
	"42803": "grouping_error",
	"42804": "datatype_mismatch",
	"42809": "wrong_object_type",
	"42830": "invalid_foreign_key",
	"42846": "cannot_coerce",
	"42883": "undefined_function",
	"42939": "reserved_name",
	"428C9": "generated_always",
	"42P01": "undefined_table",
	"42P02": "undefined_parameter",
	"42P06": "duplicate_schema",
	"42P07": "duplicate_table",
	"42P10": "invalid_column_reference",
	"42P16": "invalid_table_definition",
	"55006": "object_in_use",
	"55P03": "lock_not_available",
	"57014": "query_canceled",
	"P0001": "raise_exception",
}

// classNames names the class of a SQLSTATE, for codes without a name of their own above.
var classNames = map[string]string{
	"21": "cardinality_violation",
	"22": "data_exception",
	"23": "integrity_constraint_violation",
	"25": "invalid_transaction_state",
	"40": "transaction_rollback",
	"42": "syntax_error_or_access_rule_violation",
	"53": "insufficient_resources",
	"54": "program_limit_exceeded",
	"55": "object_not_in_prerequisite_state",
	"57": "operator_intervention",
	"P0": "plpgsql_error",
	"XX": "internal_error",
}

// Name names a SQLSTATE, or its class, or returns "" for a code it does not know.
func Name(code string) string {
	if name, known := conditionNames[code]; known {
		return name
	}
	if len(code) == 5 {
		return classNames[code[:2]]
	}
	return ""
}
