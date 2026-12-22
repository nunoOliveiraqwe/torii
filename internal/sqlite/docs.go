package sqlite

import (
	"encoding/json"

	"github.com/go-openapi/spec"
	"github.com/nunoOliveiraqwe/torii/internal/domain"
	"github.com/nunoOliveiraqwe/torii/internal/store"
	"go.uber.org/zap"
)

var _ store.DocsStore = (*DocsStore)(nil)

type DocsStore struct {
	db *DB
}

func NewDocsStore(db *DB) store.DocsStore {
	return &DocsStore{db}
}

func (d *DocsStore) SaveEndpoint(id uint, backend string, method string, path string, operation []byte) {

	db := d.db.GetDb()

	_, err := db.Exec("INSERT INTO api (backend) VALUES (LOWER(?)) ON CONFLICT(backend) DO NOTHING", backend)
	if err != nil {
		zap.S().Error("Error upserting backend", err)
		return
	}

	if id != 0 {
		_, err = db.Exec("UPDATE endpoint SET  path=$1, operation=$2 WHERE id=$3", path, operation, id)
		if err != nil {
			zap.S().Error("Error updating backend", err)
			return
		}
	} else {
		_, err = db.Exec("INSERT INTO endpoint (backend, path, method, operation) VALUES(LOWER($1), $2, LOWER($3), $4) ON CONFLICT DO UPDATE SET  path=$2, operation=$4 WHERE backend=LOWER($1) AND path=($2) AND method=LOWER($3)", backend, path, method, operation)
		if err != nil {
			zap.S().Error("Error upserting backend", err)
			return
		}
	}
}

func (d *DocsStore) GetOperationForId(id uint) (spec.Operation, error) {

	db := d.db.GetDb()

	var op = spec.Operation{}

	row := db.QueryRow("SELECT operation FROM endpoint WHERE id=?", id)
	if row == nil {
		return op, nil
	}

	var bytes []byte
	err := row.Scan(&bytes)
	if err != nil {
		return op, err
	}

	err = json.Unmarshal(bytes, &op)
	if err != nil {
		return op, err
	}

	return op, nil
}

func (d *DocsStore) GetEndpointByMethodAndPath(backend, method string) ([]domain.EndpointPath, error) {

	db := d.db.GetDb()

	result, err := db.Query(
		"SELECT id,path FROM endpoint ed WHERE ed.method=LOWER(?) AND ed.backend=LOWER(?)",
		method, backend)
	if err != nil {
		return []domain.EndpointPath{}, err
	}

	var results = make([]domain.EndpointPath, 0)
	for result.Next() {

		var p = domain.EndpointPath{
			Id:   0,
			Path: "",
		}

		err := result.Scan(&p.Id, &p.Path)
		if err != nil {
			continue
		}

		results = append(results, p)
	}

	return results, nil
}

func (d *DocsStore) GetAllOperationsForBackend(backend string) ([]domain.Endpoint, error) {

	db := d.db.GetDb()

	var result = make([]domain.Endpoint, 0)

	query, err := db.Query("SELECT method,path,operation FROM endpoint WHERE backend=LOWER(?)", backend)
	if err != nil {
		return []domain.Endpoint{}, err
	}

	for query.Next() {
		var op = spec.Operation{}

		var path string
		var method string
		var bytes []byte
		err := query.Scan(&method, &path, &bytes)
		if err != nil {
			zap.S().Errorf("Error scanning operation: %v", err)
			continue
		}

		err = json.Unmarshal(bytes, &op)
		if err != nil {
			zap.S().Errorf("Error parsing operation from JSON: %v", err)
			continue
		}

		result = append(result, domain.Endpoint{
			Path:   path,
			Method: method,
			Op:     op,
		})
	}

	return result, nil
}
