package buildings

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"time"
)

// MySQLService is the production persistence implementation.
type MySQLService struct {
	db *sql.DB
}

func NewMySQLService(db *sql.DB) *MySQLService {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS expense_categories (
		id BIGINT UNSIGNED AUTO_INCREMENT PRIMARY KEY,
		name VARCHAR(150) NOT NULL UNIQUE,
		created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`); err != nil {
		log.Printf("ensure expense_categories table: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS expenses (
		id BIGINT UNSIGNED AUTO_INCREMENT PRIMARY KEY,
		building_id BIGINT UNSIGNED NOT NULL,
		category_id BIGINT UNSIGNED NOT NULL,
		amount DECIMAL(12,2) NOT NULL,
		expense_date DATE NOT NULL,
		reference VARCHAR(191) NULL,
		notes TEXT NULL,
		created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`); err != nil {
		log.Printf("ensure expenses table: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO floors (building_id, name, description, created_at, updated_at)
		SELECT b.id, 'Ground Floor', '', NOW(), NOW() FROM buildings b
		WHERE NOT EXISTS (SELECT 1 FROM floors f WHERE f.building_id = b.id AND f.name = 'Ground Floor')`); err != nil {
		log.Printf("backfill ground floors: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO floors (building_id, name, description, created_at, updated_at)
		SELECT b.id, 'Basement', '', NOW(), NOW() FROM buildings b
		WHERE NOT EXISTS (SELECT 1 FROM floors f WHERE f.building_id = b.id AND f.name = 'Basement')`); err != nil {
		log.Printf("backfill basements: %v", err)
	}
	reconcileUnitStatus(db)
	return &MySQLService{db: db}
}

// reconcileUnitStatus makes room status follow the contracts: a room with an
// Active contract is Occupied, and an Occupied room with none is Vacant. It
// repairs rooms that drifted out of sync (Reserved and Maintenance are untouched).
func reconcileUnitStatus(db *sql.DB) {
	if _, err := db.Exec(`UPDATE units u SET u.status = 'Occupied' WHERE u.status = 'Vacant' AND EXISTS (SELECT 1 FROM contracts c WHERE c.unit_id = u.id AND c.status = 'Active')`); err != nil {
		log.Printf("reconcile occupied rooms: %v", err)
	}
	if _, err := db.Exec(`UPDATE units u SET u.status = 'Vacant' WHERE u.status = 'Occupied' AND NOT EXISTS (SELECT 1 FROM contracts c WHERE c.unit_id = u.id AND c.status = 'Active')`); err != nil {
		log.Printf("reconcile vacant rooms: %v", err)
	}
}

func (s *MySQLService) CreateBuilding(building Building) (*Building, error) {
	if building.Name == "" || building.Code == "" || building.Address == "" {
		return nil, errors.New("building name, code, and address are required")
	}
	building.CreatedAt = time.Now()
	building.UpdatedAt = building.CreatedAt
	tx, err := s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("start building transaction: %w", err)
	}
	result, err := tx.Exec(`INSERT INTO buildings (name, code, address, description, number_of_floors, status, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, building.Name, building.Code, building.Address, building.Description, building.Floors, building.Status, building.CreatedAt, building.UpdatedAt)
	if err != nil {
		_ = tx.Rollback()
		return nil, fmt.Errorf("save building: %w", err)
	}
	building.ID, err = databaseID(result)
	if err != nil {
		_ = tx.Rollback()
		return nil, fmt.Errorf("read building id: %w", err)
	}
	for floorNumber := -1; floorNumber <= building.Floors; floorNumber++ {
		floorName := fmt.Sprintf("Floor %d", floorNumber)
		switch floorNumber {
		case -1:
			floorName = "Basement"
		case 0:
			floorName = "Ground Floor"
		}
		if _, err := tx.Exec(`INSERT INTO floors (building_id, name, description, created_at, updated_at) VALUES (?, ?, '', ?, ?)`, building.ID, floorName, building.CreatedAt, building.UpdatedAt); err != nil {
			_ = tx.Rollback()
			return nil, fmt.Errorf("create floor %d: %w", floorNumber, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit building: %w", err)
	}
	return &building, nil
}

func databaseID(result sql.Result) (uint64, error) {
	id, err := result.LastInsertId()
	if err != nil {
		return 0, err
	}
	return uint64(id), nil
}

func (s *MySQLService) ListBuildings() []*Building {
	rows, err := s.db.Query(`SELECT b.id, b.name, b.code, b.address, COALESCE(b.description, ''), b.number_of_floors, (SELECT COUNT(*) FROM units u WHERE u.building_id = b.id), b.status, b.created_at, b.updated_at FROM buildings b ORDER BY b.created_at DESC`)
	if err != nil {
		return []*Building{}
	}
	defer rows.Close()
	items := make([]*Building, 0)
	for rows.Next() {
		item := &Building{}
		if rows.Scan(&item.ID, &item.Name, &item.Code, &item.Address, &item.Description, &item.Floors, &item.UnitCount, &item.Status, &item.CreatedAt, &item.UpdatedAt) == nil {
			items = append(items, item)
		}
	}
	return items
}

func (s *MySQLService) CreateFloor(floor Floor) (*Floor, error) {
	if floor.BuildingID == 0 || floor.Name == "" {
		return nil, errors.New("building id and floor name are required")
	}
	floor.CreatedAt = time.Now()
	floor.UpdatedAt = floor.CreatedAt
	result, err := s.db.Exec(`INSERT INTO floors (building_id, name, description, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`, floor.BuildingID, floor.Name, floor.Description, floor.CreatedAt, floor.UpdatedAt)
	if err != nil {
		return nil, fmt.Errorf("save floor: %w", err)
	}
	floor.ID, err = databaseID(result)
	if err != nil {
		return nil, fmt.Errorf("read floor id: %w", err)
	}
	return &floor, nil
}

func (s *MySQLService) ListFloorsByBuilding(buildingID uint64) []*Floor {
	query := `SELECT id, building_id, name, description, created_at, updated_at FROM floors`
	args := []interface{}{}
	if buildingID != 0 {
		query += ` WHERE building_id = ?`
		args = append(args, buildingID)
	}
	query += ` ORDER BY building_id, CASE name WHEN 'Basement' THEN 0 WHEN 'Ground Floor' THEN 1 ELSE 2 END, id`
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return []*Floor{}
	}
	defer rows.Close()
	items := make([]*Floor, 0)
	for rows.Next() {
		item := &Floor{}
		if rows.Scan(&item.ID, &item.BuildingID, &item.Name, &item.Description, &item.CreatedAt, &item.UpdatedAt) == nil {
			items = append(items, item)
		}
	}
	return items
}

func (s *MySQLService) CreateUnit(unit Unit) (*Unit, error) {
	if unit.BuildingID == 0 || unit.Number == "" || unit.Type == "" {
		return nil, errors.New("building id, unit number, and unit type are required")
	}
	var existing int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM units WHERE building_id = ? AND unit_number = ?`, unit.BuildingID, unit.Number).Scan(&existing); err != nil {
		return nil, fmt.Errorf("check unit number: %w", err)
	}
	if existing > 0 {
		return nil, errors.New("a room with this number already exists in this building")
	}
	unit.CreatedAt = time.Now()
	unit.UpdatedAt = unit.CreatedAt
	unit.Status = "Vacant"
	result, err := s.db.Exec(`INSERT INTO units (building_id, floor_id, unit_number, unit_type, description, base_rent, status, created_at, updated_at) VALUES (?, NULLIF(?, 0), ?, ?, ?, ?, ?, ?, ?)`, unit.BuildingID, unit.FloorID, unit.Number, unit.Type, unit.Description, unit.BaseRent, unit.Status, unit.CreatedAt, unit.UpdatedAt)
	if err != nil {
		return nil, fmt.Errorf("save unit: %w", err)
	}
	unit.ID, err = databaseID(result)
	if err != nil {
		return nil, fmt.Errorf("read unit id: %w", err)
	}
	return &unit, nil
}

func (s *MySQLService) ListUnitsByBuilding(buildingID uint64) []*Unit {
	query := `SELECT id, building_id, COALESCE(floor_id, 0), unit_number, unit_type, COALESCE(description, ''), COALESCE(base_rent, 0), status, created_at, updated_at FROM units`
	args := []interface{}{}
	if buildingID != 0 {
		query += ` WHERE building_id = ?`
		args = append(args, buildingID)
	}
	query += ` ORDER BY unit_number`
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return []*Unit{}
	}
	defer rows.Close()
	items := make([]*Unit, 0)
	for rows.Next() {
		item := &Unit{}
		if rows.Scan(&item.ID, &item.BuildingID, &item.FloorID, &item.Number, &item.Type, &item.Description, &item.BaseRent, &item.Status, &item.CreatedAt, &item.UpdatedAt) == nil {
			items = append(items, item)
		}
	}
	return items
}

func (s *MySQLService) GetUnit(id uint64) (*Unit, error) {
	unit := &Unit{}
	err := s.db.QueryRow(`SELECT id, building_id, COALESCE(floor_id, 0), unit_number, unit_type, COALESCE(description, ''), COALESCE(base_rent, 0), status, created_at, updated_at FROM units WHERE id = ?`, id).Scan(&unit.ID, &unit.BuildingID, &unit.FloorID, &unit.Number, &unit.Type, &unit.Description, &unit.BaseRent, &unit.Status, &unit.CreatedAt, &unit.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUnitNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get unit: %w", err)
	}
	return unit, nil
}

func (s *MySQLService) UpdateUnit(unit Unit) (*Unit, error) {
	if unit.ID == 0 || unit.Number == "" || unit.Type == "" {
		return nil, errors.New("unit id, number, and type are required")
	}
	_, err := s.db.Exec(`UPDATE units SET floor_id = NULLIF(?, 0), unit_number = ?, unit_type = ?, description = ?, base_rent = ?, updated_at = ? WHERE id = ?`, unit.FloorID, unit.Number, unit.Type, unit.Description, unit.BaseRent, time.Now(), unit.ID)
	if err != nil {
		return nil, fmt.Errorf("update unit: %w", err)
	}
	return s.GetUnit(unit.ID)
}

func (s *MySQLService) DeleteUnit(id uint64) error {
	result, err := s.db.Exec(`DELETE FROM units WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete unit: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil || count == 0 {
		return ErrUnitNotFound
	}
	return nil
}

func (s *MySQLService) CreateTenant(tenant Tenant) (*Tenant, error) {
	if tenant.BuildingID == 0 || tenant.Type == "" || (tenant.FullName == "" && tenant.CompanyName == "") {
		return nil, errors.New("building, tenant type, and name are required")
	}
	tenant.CreatedAt = time.Now()
	tenant.UpdatedAt = tenant.CreatedAt
	result, err := s.db.Exec(`INSERT INTO tenants (building_id, tenant_type, full_name, company_name, contact_person, phone, email, address, id_number, registration_reference, notes, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, tenant.BuildingID, tenant.Type, tenant.FullName, tenant.CompanyName, tenant.ContactPerson, tenant.Phone, tenant.Email, tenant.Address, tenant.IDNumber, tenant.RegistrationRef, tenant.Notes, tenant.CreatedAt, tenant.UpdatedAt)
	if err != nil {
		return nil, fmt.Errorf("save tenant: %w", err)
	}
	tenant.ID, err = databaseID(result)
	if err != nil {
		return nil, fmt.Errorf("read tenant id: %w", err)
	}
	return &tenant, nil
}

func (s *MySQLService) ListTenants(buildingID uint64) []*Tenant {
	query := `SELECT t.id, t.building_id, t.tenant_type, t.full_name, t.company_name, t.contact_person, t.phone, t.email, t.address, t.id_number, t.registration_reference, t.notes, t.created_at, t.updated_at FROM tenants t`
	args := []interface{}{}
	if buildingID != 0 {
		query += ` WHERE t.building_id = ?`
		args = append(args, buildingID)
	}
	query += ` ORDER BY t.created_at DESC`
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return []*Tenant{}
	}
	defer rows.Close()
	items := make([]*Tenant, 0)
	for rows.Next() {
		item := &Tenant{}
		if rows.Scan(&item.ID, &item.BuildingID, &item.Type, &item.FullName, &item.CompanyName, &item.ContactPerson, &item.Phone, &item.Email, &item.Address, &item.IDNumber, &item.RegistrationRef, &item.Notes, &item.CreatedAt, &item.UpdatedAt) == nil {
			items = append(items, item)
		}
	}
	return items
}

func (s *MySQLService) GetTenant(id uint64) (*Tenant, error) {
	tenant := &Tenant{}
	err := s.db.QueryRow(`SELECT id, building_id, tenant_type, full_name, company_name, contact_person, phone, email, address, id_number, registration_reference, notes, created_at, updated_at FROM tenants WHERE id = ?`, id).Scan(&tenant.ID, &tenant.BuildingID, &tenant.Type, &tenant.FullName, &tenant.CompanyName, &tenant.ContactPerson, &tenant.Phone, &tenant.Email, &tenant.Address, &tenant.IDNumber, &tenant.RegistrationRef, &tenant.Notes, &tenant.CreatedAt, &tenant.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrTenantNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get tenant: %w", err)
	}
	return tenant, nil
}

func (s *MySQLService) UpdateTenant(tenant Tenant) (*Tenant, error) {
	if tenant.ID == 0 || tenant.Type == "" || (tenant.FullName == "" && tenant.CompanyName == "") {
		return nil, errors.New("tenant id, type, and name are required")
	}
	_, err := s.db.Exec(`UPDATE tenants SET tenant_type = ?, full_name = ?, company_name = ?, contact_person = ?, phone = ?, email = ?, address = ?, id_number = ?, registration_reference = ?, notes = ?, updated_at = ? WHERE id = ?`, tenant.Type, tenant.FullName, tenant.CompanyName, tenant.ContactPerson, tenant.Phone, tenant.Email, tenant.Address, tenant.IDNumber, tenant.RegistrationRef, tenant.Notes, time.Now(), tenant.ID)
	if err != nil {
		return nil, fmt.Errorf("update tenant: %w", err)
	}
	return s.GetTenant(tenant.ID)
}

func (s *MySQLService) DeleteTenant(id uint64) error {
	var contractCount int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM contracts WHERE tenant_id = ?`, id).Scan(&contractCount); err != nil {
		return fmt.Errorf("check tenant contracts: %w", err)
	}
	if contractCount > 0 {
		return ErrTenantHasContracts
	}
	result, err := s.db.Exec(`DELETE FROM tenants WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete tenant: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil || count == 0 {
		return ErrTenantNotFound
	}
	return nil
}

// lockUnit locks the room's row so contract checks and writes for one room run
// one at a time, even when two requests arrive together.
func lockUnit(tx *sql.Tx, unitID uint64) error {
	var id uint64
	err := tx.QueryRow(`SELECT id FROM units WHERE id = ? FOR UPDATE`, unitID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrUnitNotFound
	}
	if err != nil {
		return fmt.Errorf("lock room: %w", err)
	}
	return nil
}

func ensureNoOtherActiveContract(tx *sql.Tx, unitID, exceptContractID uint64) error {
	var active int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM contracts WHERE unit_id = ? AND status = 'Active' AND id <> ?`, unitID, exceptContractID).Scan(&active); err != nil {
		return fmt.Errorf("check room contracts: %w", err)
	}
	if active > 0 {
		return ErrUnitHasActiveContract
	}
	return nil
}

func (s *MySQLService) CreateContract(contract Contract) (*Contract, error) {
	if contract.UnitID == 0 || contract.TenantID == 0 || contract.ContractType == "" {
		return nil, errors.New("unit id, tenant id, and contract type are required")
	}
	if contract.Status == "" {
		contract.Status = "Active"
	}
	contract.CreatedAt = time.Now()
	contract.UpdatedAt = contract.CreatedAt
	description := contract.Terms
	if contract.Notes != "" {
		if description != "" {
			description += "\n\n"
		}
		description += contract.Notes
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("begin contract: %w", err)
	}
	defer tx.Rollback()
	if err := lockUnit(tx, contract.UnitID); err != nil {
		return nil, err
	}
	if contract.Status == "Active" || contract.Status == "Draft" {
		var duplicates int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM contracts WHERE unit_id = ? AND tenant_id = ? AND status IN ('Active', 'Draft')`, contract.UnitID, contract.TenantID).Scan(&duplicates); err != nil {
			return nil, fmt.Errorf("check duplicate contract: %w", err)
		}
		if duplicates > 0 {
			return nil, ErrDuplicateContract
		}
	}
	if contract.Status == "Active" {
		if err := ensureNoOtherActiveContract(tx, contract.UnitID, 0); err != nil {
			return nil, err
		}
	}
	result, err := tx.Exec(`INSERT INTO contracts (unit_id, tenant_id, contract_type, start_date, end_date, amount, payment_frequency, status, description, created_at, updated_at) VALUES (?, ?, ?, ?, NULLIF(?, ''), ?, ?, ?, ?, ?, ?)`, contract.UnitID, contract.TenantID, contract.ContractType, contract.StartDate, contract.EndDate, contract.MonthlyRent, contract.PaymentFrequency, contract.Status, description, contract.CreatedAt, contract.UpdatedAt)
	if err != nil {
		return nil, fmt.Errorf("save contract: %w", err)
	}
	contract.ID, err = databaseID(result)
	if err != nil {
		return nil, fmt.Errorf("read contract id: %w", err)
	}
	if contract.Status == "Active" {
		if _, err := tx.Exec(`UPDATE units SET status = 'Occupied' WHERE id = ?`, contract.UnitID); err != nil {
			return nil, fmt.Errorf("mark unit occupied: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit contract: %w", err)
	}
	return &contract, nil
}

func (s *MySQLService) ListContracts(buildingID uint64) []*Contract {
	query := `SELECT c.id, u.building_id, c.unit_id, c.tenant_id, c.contract_type, c.start_date, COALESCE(c.end_date, ''), c.amount, '', c.payment_frequency, '', COALESCE(c.description, ''), c.status, '', c.created_at, c.updated_at FROM contracts c JOIN units u ON u.id = c.unit_id`
	args := []interface{}{}
	if buildingID != 0 {
		query += ` WHERE u.building_id = ?`
		args = append(args, buildingID)
	}
	query += ` ORDER BY c.created_at DESC`
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return []*Contract{}
	}
	defer rows.Close()
	items := make([]*Contract, 0)
	for rows.Next() {
		item := &Contract{}
		if rows.Scan(&item.ID, &item.BuildingID, &item.UnitID, &item.TenantID, &item.ContractType, &item.StartDate, &item.EndDate, &item.MonthlyRent, &item.PaymentMethod, &item.PaymentFrequency, &item.UtilityResponsibility, &item.Terms, &item.Status, &item.Notes, &item.CreatedAt, &item.UpdatedAt) == nil {
			items = append(items, item)
		}
	}
	return items
}

func (s *MySQLService) GetContract(id uint64) (*Contract, error) {
	contract := &Contract{}
	err := s.db.QueryRow(`SELECT id, unit_id, tenant_id, contract_type, start_date, COALESCE(end_date, ''), amount, '', payment_frequency, '', COALESCE(description, ''), status, '', created_at, updated_at FROM contracts WHERE id = ?`, id).Scan(&contract.ID, &contract.UnitID, &contract.TenantID, &contract.ContractType, &contract.StartDate, &contract.EndDate, &contract.MonthlyRent, &contract.PaymentMethod, &contract.PaymentFrequency, &contract.UtilityResponsibility, &contract.Terms, &contract.Status, &contract.Notes, &contract.CreatedAt, &contract.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrContractNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get contract: %w", err)
	}
	return contract, nil
}

func (s *MySQLService) UpdateContract(contract Contract) (*Contract, error) {
	if contract.ID == 0 || contract.Status == "" {
		return nil, errors.New("contract id and status are required")
	}
	description := contract.Terms
	if contract.Notes != "" {
		if description != "" {
			description += "\n\n"
		}
		description += contract.Notes
	}
	var unitID uint64
	if err := s.db.QueryRow(`SELECT unit_id FROM contracts WHERE id = ?`, contract.ID).Scan(&unitID); errors.Is(err, sql.ErrNoRows) {
		return nil, ErrContractNotFound
	} else if err != nil {
		return nil, fmt.Errorf("load contract: %w", err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("begin contract update: %w", err)
	}
	defer tx.Rollback()
	if err := lockUnit(tx, unitID); err != nil {
		return nil, err
	}
	if contract.Status == "Active" {
		if err := ensureNoOtherActiveContract(tx, unitID, contract.ID); err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(`UPDATE contracts SET contract_type = ?, start_date = ?, end_date = NULLIF(?, ''), amount = ?, payment_frequency = ?, status = ?, description = ?, updated_at = ? WHERE id = ?`, contract.ContractType, contract.StartDate, contract.EndDate, contract.MonthlyRent, contract.PaymentFrequency, contract.Status, description, time.Now(), contract.ID); err != nil {
		return nil, fmt.Errorf("update contract: %w", err)
	}
	switch contract.Status {
	case "Active":
		_, err = tx.Exec(`UPDATE units SET status = 'Occupied' WHERE id = ?`, unitID)
	case "Cancelled", "Expired":
		var stillActive int
		if err = tx.QueryRow(`SELECT COUNT(*) FROM contracts WHERE unit_id = ? AND status = 'Active'`, unitID).Scan(&stillActive); err == nil && stillActive == 0 {
			_, err = tx.Exec(`UPDATE units SET status = 'Vacant' WHERE id = ? AND status = 'Occupied'`, unitID)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("update room status: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit contract update: %w", err)
	}
	return s.GetContract(contract.ID)
}

func (s *MySQLService) DeleteContract(id uint64) error {
	var invoiceCount, documentCount int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM invoices WHERE contract_id = ?`, id).Scan(&invoiceCount); err != nil {
		return fmt.Errorf("check contract invoices: %w", err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM documents WHERE entity_type = 'contract' AND entity_id = ?`, id).Scan(&documentCount); err != nil {
		return fmt.Errorf("check contract documents: %w", err)
	}
	if invoiceCount > 0 || documentCount > 0 {
		return ErrContractHasRecords
	}
	contract, err := s.GetContract(id)
	if err != nil {
		return err
	}
	result, err := s.db.Exec(`DELETE FROM contracts WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete contract: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil || count == 0 {
		return ErrContractNotFound
	}
	if _, err := s.db.Exec(`UPDATE units SET status = 'Vacant' WHERE id = ? AND status = 'Occupied' AND NOT EXISTS (SELECT 1 FROM contracts WHERE unit_id = ? AND status = 'Active')`, contract.UnitID, contract.UnitID); err != nil {
		return fmt.Errorf("mark unit vacant: %w", err)
	}
	return nil
}

func (s *MySQLService) CreateDocument(document Document) (*Document, error) {
	if document.ContractID == 0 || document.Name == "" || document.Path == "" {
		return nil, errors.New("contract id, document name, and path are required")
	}
	document.CreatedAt = time.Now()
	result, err := s.db.Exec(`INSERT INTO documents (entity_type, entity_id, file_name, original_name, file_path, mime_type, uploaded_by, created_at) VALUES ('contract', ?, ?, ?, ?, ?, NULL, ?)`, document.ContractID, document.Name, document.OriginalName, document.Path, document.MimeType, document.CreatedAt)
	if err != nil {
		return nil, fmt.Errorf("save document: %w", err)
	}
	document.ID, err = databaseID(result)
	if err != nil {
		return nil, fmt.Errorf("read document id: %w", err)
	}
	return &document, nil
}

func (s *MySQLService) ListDocumentsByContract(contractID uint64) []*Document {
	rows, err := s.db.Query(`SELECT id, entity_id, file_name, original_name, file_path, mime_type, created_at FROM documents WHERE entity_type = 'contract' AND entity_id = ? ORDER BY created_at DESC`, contractID)
	if err != nil {
		return []*Document{}
	}
	defer rows.Close()
	items := make([]*Document, 0)
	for rows.Next() {
		item := &Document{}
		if rows.Scan(&item.ID, &item.ContractID, &item.Name, &item.OriginalName, &item.Path, &item.MimeType, &item.CreatedAt) == nil {
			items = append(items, item)
		}
	}
	return items
}

func (s *MySQLService) CreateInvoice(invoice Invoice) (*Invoice, error) {
	if invoice.ContractID == 0 || invoice.TenantID == 0 || invoice.UnitID == 0 || invoice.Number == "" {
		return nil, errors.New("contract id, tenant id, unit id, and invoice number are required")
	}
	invoice.CreatedAt = time.Now()
	invoice.UpdatedAt = invoice.CreatedAt
	result, err := s.db.Exec(`INSERT INTO invoices (tenant_id, building_id, unit_id, contract_id, invoice_number, amount, issue_date, due_date, description, status, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, invoice.TenantID, invoice.BuildingID, invoice.UnitID, invoice.ContractID, invoice.Number, invoice.Amount, invoice.IssueDate, invoice.DueDate, invoice.Description, invoice.Status, invoice.CreatedAt, invoice.UpdatedAt)
	if err != nil {
		return nil, fmt.Errorf("save invoice: %w", err)
	}
	invoice.ID, err = databaseID(result)
	if err != nil {
		return nil, fmt.Errorf("read invoice id: %w", err)
	}
	return &invoice, nil
}

func (s *MySQLService) ListInvoices(buildingID uint64) []*Invoice {
	query := `SELECT id, contract_id, tenant_id, building_id, unit_id, invoice_number, issue_date, due_date, amount, description, status, created_at, updated_at FROM invoices`
	args := []interface{}{}
	if buildingID != 0 {
		query += ` WHERE building_id = ?`
		args = append(args, buildingID)
	}
	query += ` ORDER BY created_at DESC`
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return []*Invoice{}
	}
	defer rows.Close()
	items := make([]*Invoice, 0)
	for rows.Next() {
		item := &Invoice{}
		if rows.Scan(&item.ID, &item.ContractID, &item.TenantID, &item.BuildingID, &item.UnitID, &item.Number, &item.IssueDate, &item.DueDate, &item.Amount, &item.Description, &item.Status, &item.CreatedAt, &item.UpdatedAt) == nil {
			items = append(items, item)
		}
	}
	return items
}

func (s *MySQLService) CreatePayment(payment Payment) (*Payment, error) {
	if payment.InvoiceID == 0 || payment.PaymentReference == "" || payment.Amount <= 0 || payment.PaymentMethod == "" {
		return nil, errors.New("invoice, payment reference, amount, and payment method are required")
	}
	var invoice Invoice
	err := s.db.QueryRow(`SELECT tenant_id, building_id, unit_id, amount FROM invoices WHERE id = ?`, payment.InvoiceID).Scan(&invoice.TenantID, &invoice.BuildingID, &invoice.UnitID, &invoice.Amount)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errors.New("invoice not found")
	}
	if err != nil {
		return nil, fmt.Errorf("load invoice: %w", err)
	}
	var paid float64
	if err := s.db.QueryRow(`SELECT COALESCE(SUM(amount), 0) FROM payments WHERE invoice_id = ?`, payment.InvoiceID).Scan(&paid); err != nil {
		return nil, fmt.Errorf("load invoice balance: %w", err)
	}
	if payment.Amount > invoice.Amount-paid {
		return nil, errors.New("payment exceeds the invoice balance")
	}
	var methodID uint64
	if err := s.db.QueryRow(`SELECT id FROM payment_methods WHERE name = ?`, payment.PaymentMethod).Scan(&methodID); err != nil {
		return nil, errors.New("payment method not found")
	}
	payment.TenantID, payment.BuildingID, payment.UnitID = invoice.TenantID, invoice.BuildingID, invoice.UnitID
	payment.CreatedAt = time.Now()
	result, err := s.db.Exec(`INSERT INTO payments (tenant_id, invoice_id, building_id, unit_id, payment_reference, amount, payment_date, payment_method_id, receipt_number, notes, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), ?)`, payment.TenantID, payment.InvoiceID, payment.BuildingID, payment.UnitID, payment.PaymentReference, payment.Amount, payment.PaymentDate, methodID, payment.ReceiptNumber, payment.Notes, payment.CreatedAt)
	if err != nil {
		return nil, fmt.Errorf("save payment: %w", err)
	}
	payment.ID, err = databaseID(result)
	if err != nil {
		return nil, fmt.Errorf("read payment id: %w", err)
	}
	if err := s.db.QueryRow(`SELECT COALESCE(SUM(amount), 0) FROM payments WHERE invoice_id = ?`, payment.InvoiceID).Scan(&paid); err == nil {
		status := "Partially Paid"
		if paid >= invoice.Amount {
			status = "Paid"
		}
		_, _ = s.db.Exec(`UPDATE invoices SET status = ? WHERE id = ?`, status, payment.InvoiceID)
	}
	return &payment, nil
}

func (s *MySQLService) ListPayments(buildingID uint64) []*Payment {
	query := `SELECT p.id, p.tenant_id, p.invoice_id, p.building_id, p.unit_id, p.payment_reference, p.amount, p.payment_date, pm.name, COALESCE(p.receipt_number, ''), COALESCE(p.notes, ''), p.created_at FROM payments p JOIN payment_methods pm ON pm.id = p.payment_method_id`
	args := []interface{}{}
	if buildingID != 0 {
		query += ` WHERE p.building_id = ?`
		args = append(args, buildingID)
	}
	query += ` ORDER BY p.created_at DESC`
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return []*Payment{}
	}
	defer rows.Close()
	items := make([]*Payment, 0)
	for rows.Next() {
		item := &Payment{}
		if rows.Scan(&item.ID, &item.TenantID, &item.InvoiceID, &item.BuildingID, &item.UnitID, &item.PaymentReference, &item.Amount, &item.PaymentDate, &item.PaymentMethod, &item.ReceiptNumber, &item.Notes, &item.CreatedAt) == nil {
			items = append(items, item)
		}
	}
	return items
}

func (s *MySQLService) UpdateBuilding(building Building) (*Building, error) {
	if building.ID == 0 || building.Name == "" || building.Code == "" || building.Address == "" {
		return nil, errors.New("building name, code, and address are required")
	}
	if _, err := s.db.Exec(`UPDATE buildings SET name = ?, code = ?, address = ?, description = ?, status = ?, updated_at = ? WHERE id = ?`, building.Name, building.Code, building.Address, building.Description, building.Status, time.Now(), building.ID); err != nil {
		return nil, fmt.Errorf("update building: %w", err)
	}
	for _, item := range s.ListBuildings() {
		if item.ID == building.ID {
			return item, nil
		}
	}
	return nil, ErrBuildingNotFound
}

func (s *MySQLService) DeleteBuilding(id uint64) error {
	for _, table := range []string{"units", "tenants", "expenses"} {
		var count int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE building_id = ?`, id).Scan(&count); err != nil {
			return fmt.Errorf("check building %s: %w", table, err)
		}
		if count > 0 {
			return ErrBuildingHasRecords
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin delete building: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM floors WHERE building_id = ?`, id); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("delete building floors: %w", err)
	}
	result, err := tx.Exec(`DELETE FROM buildings WHERE id = ?`, id)
	if err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("delete building: %w", err)
	}
	if count, err := result.RowsAffected(); err != nil || count == 0 {
		_ = tx.Rollback()
		return ErrBuildingNotFound
	}
	return tx.Commit()
}

func (s *MySQLService) DeleteInvoice(id uint64) error {
	var paymentCount int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM payments WHERE invoice_id = ?`, id).Scan(&paymentCount); err != nil {
		return fmt.Errorf("check invoice payments: %w", err)
	}
	if paymentCount > 0 {
		return ErrInvoiceHasPayments
	}
	result, err := s.db.Exec(`DELETE FROM invoices WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete invoice: %w", err)
	}
	if count, err := result.RowsAffected(); err != nil || count == 0 {
		return ErrInvoiceNotFound
	}
	return nil
}

func (s *MySQLService) DeletePayment(id uint64) error {
	var invoiceID uint64
	if err := s.db.QueryRow(`SELECT invoice_id FROM payments WHERE id = ?`, id).Scan(&invoiceID); errors.Is(err, sql.ErrNoRows) {
		return ErrPaymentNotFound
	} else if err != nil {
		return fmt.Errorf("load payment: %w", err)
	}
	if _, err := s.db.Exec(`DELETE FROM payments WHERE id = ?`, id); err != nil {
		return fmt.Errorf("delete payment: %w", err)
	}
	var total, paid float64
	if err := s.db.QueryRow(`SELECT i.amount, COALESCE((SELECT SUM(p.amount) FROM payments p WHERE p.invoice_id = i.id), 0) FROM invoices i WHERE i.id = ?`, invoiceID).Scan(&total, &paid); err == nil {
		_, _ = s.db.Exec(`UPDATE invoices SET status = ? WHERE id = ?`, invoiceStatusFor(paid, total), invoiceID)
	}
	return nil
}

func (s *MySQLService) DashboardSummary(buildingID uint64) DashboardSummary {
	summary := DashboardSummary{}
	for _, counter := range []struct {
		table       string
		destination *int
	}{{"buildings", &summary.Buildings}, {"floors", &summary.Floors}, {"units", &summary.Units}, {"tenants", &summary.Tenants}, {"contracts", &summary.Contracts}, {"invoices", &summary.Invoices}} {
		query := "SELECT COUNT(*) FROM " + counter.table
		args := []interface{}{}
		if buildingID != 0 {
			switch counter.table {
			case "buildings":
				query += " WHERE id = ?"
			case "tenants":
				query = "SELECT COUNT(DISTINCT c.tenant_id) FROM contracts c JOIN units u ON u.id = c.unit_id WHERE u.building_id = ?"
			case "contracts":
				query = "SELECT COUNT(*) FROM contracts c JOIN units u ON u.id = c.unit_id WHERE u.building_id = ?"
			default:
				query += " WHERE building_id = ?"
			}
			args = append(args, buildingID)
		}
		_ = s.db.QueryRow(query, args...).Scan(counter.destination)
	}
	return summary
}

func (s *MySQLService) CreateExpenseCategory(category ExpenseCategory) (*ExpenseCategory, error) {
	if category.Name == "" {
		return nil, errors.New("expense category name is required")
	}
	result, err := s.db.Exec(`INSERT INTO expense_categories (name) VALUES (?)`, category.Name)
	if err != nil {
		return nil, fmt.Errorf("save expense category: %w", err)
	}
	category.ID, err = databaseID(result)
	if err != nil {
		return nil, fmt.Errorf("read expense category id: %w", err)
	}
	return s.getExpenseCategory(category.ID)
}

func (s *MySQLService) getExpenseCategory(id uint64) (*ExpenseCategory, error) {
	item := &ExpenseCategory{}
	err := s.db.QueryRow(`SELECT id, name, created_at FROM expense_categories WHERE id = ?`, id).Scan(&item.ID, &item.Name, &item.CreatedAt)
	if err != nil {
		return nil, fmt.Errorf("read expense category: %w", err)
	}
	return item, nil
}

func (s *MySQLService) ListExpenseCategories() []*ExpenseCategory {
	rows, err := s.db.Query(`SELECT id, name, created_at FROM expense_categories ORDER BY name`)
	if err != nil {
		return []*ExpenseCategory{}
	}
	defer rows.Close()
	items := make([]*ExpenseCategory, 0)
	for rows.Next() {
		item := &ExpenseCategory{}
		if rows.Scan(&item.ID, &item.Name, &item.CreatedAt) == nil {
			items = append(items, item)
		}
	}
	return items
}

func (s *MySQLService) CreateExpense(expense Expense) (*Expense, error) {
	if expense.BuildingID == 0 || expense.CategoryID == 0 || expense.Amount <= 0 || expense.ExpenseDate == "" {
		return nil, errors.New("building, category, amount, and date are required")
	}
	result, err := s.db.Exec(`INSERT INTO expenses (building_id, category_id, amount, expense_date, reference, notes) VALUES (?, ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''))`, expense.BuildingID, expense.CategoryID, expense.Amount, expense.ExpenseDate, expense.Reference, expense.Notes)
	if err != nil {
		return nil, fmt.Errorf("save expense: %w", err)
	}
	expense.ID, err = databaseID(result)
	if err != nil {
		return nil, fmt.Errorf("read expense id: %w", err)
	}
	return s.getExpense(expense.ID)
}

func (s *MySQLService) getExpense(id uint64) (*Expense, error) {
	item := &Expense{}
	err := s.db.QueryRow(`SELECT id, building_id, category_id, amount, expense_date, COALESCE(reference, ''), COALESCE(notes, ''), created_at FROM expenses WHERE id = ?`, id).Scan(&item.ID, &item.BuildingID, &item.CategoryID, &item.Amount, &item.ExpenseDate, &item.Reference, &item.Notes, &item.CreatedAt)
	if err != nil {
		return nil, fmt.Errorf("read expense: %w", err)
	}
	return item, nil
}

func (s *MySQLService) ListExpenses(buildingID uint64) []*Expense {
	query := `SELECT id, building_id, category_id, amount, expense_date, COALESCE(reference, ''), COALESCE(notes, ''), created_at FROM expenses`
	args := []interface{}{}
	if buildingID != 0 {
		query += ` WHERE building_id = ?`
		args = append(args, buildingID)
	}
	query += ` ORDER BY expense_date DESC, id DESC`
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return []*Expense{}
	}
	defer rows.Close()
	items := make([]*Expense, 0)
	for rows.Next() {
		item := &Expense{}
		if rows.Scan(&item.ID, &item.BuildingID, &item.CategoryID, &item.Amount, &item.ExpenseDate, &item.Reference, &item.Notes, &item.CreatedAt) == nil {
			items = append(items, item)
		}
	}
	return items
}
