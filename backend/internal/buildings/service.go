package buildings

import (
	"errors"
	"fmt"
	"time"
)

var (
	ErrBuildingNotFound      = errors.New("building not found")
	ErrFloorNotFound         = errors.New("floor not found")
	ErrUnitNotFound          = errors.New("unit not found")
	ErrTenantNotFound        = errors.New("tenant not found")
	ErrTenantHasContracts    = errors.New("cannot delete a tenant with rented units")
	ErrContractNotFound      = errors.New("contract not found")
	ErrContractHasRecords    = errors.New("cannot delete a contract with invoices or signed documents")
	ErrInvoiceNotFound       = errors.New("invoice not found")
	ErrPaymentNotFound       = errors.New("payment not found")
	ErrBuildingHasRecords    = errors.New("cannot delete a building that still has rooms, tenants, or expenses")
	ErrInvoiceHasPayments    = errors.New("delete this invoice's payments first")
	ErrDuplicateContract     = errors.New("this tenant already has a contract for this room")
	ErrUnitHasActiveContract = errors.New("this room already has an active contract")
)

// Service is a simple in-memory implementation for the initial MVP.
type Service struct {
	buildings         map[uint64]*Building
	floors            map[uint64]*Floor
	units             map[uint64]*Unit
	tenants           map[uint64]*Tenant
	contracts         map[uint64]*Contract
	invoices          map[uint64]*Invoice
	payments          map[uint64]*Payment
	documents         map[uint64]*Document
	expenseCategories map[uint64]*ExpenseCategory
	expenses          map[uint64]*Expense
}

func NewService() *Service {
	return &Service{
		buildings: map[uint64]*Building{}, floors: map[uint64]*Floor{}, units: map[uint64]*Unit{},
		tenants: map[uint64]*Tenant{}, contracts: map[uint64]*Contract{}, invoices: map[uint64]*Invoice{},
		payments: map[uint64]*Payment{}, documents: map[uint64]*Document{}, expenseCategories: map[uint64]*ExpenseCategory{}, expenses: map[uint64]*Expense{},
	}
}

func (s *Service) CreateBuilding(b Building) (*Building, error) {
	if b.ID == 0 {
		b.ID = uint64(len(s.buildings) + 1)
	}
	if b.Name == "" {
		return nil, errors.New("building name is required")
	}
	if b.Code == "" {
		return nil, errors.New("building code is required")
	}

	s.buildings[b.ID] = &b
	for floorNumber := -1; floorNumber <= b.Floors; floorNumber++ {
		floorID := uint64(len(s.floors) + 1)
		floorName := fmt.Sprintf("Floor %d", floorNumber)
		switch floorNumber {
		case -1:
			floorName = "Basement"
		case 0:
			floorName = "Ground Floor"
		}
		s.floors[floorID] = &Floor{ID: floorID, BuildingID: b.ID, Name: floorName}
	}
	return s.buildings[b.ID], nil
}

func (s *Service) ListBuildings() []*Building {
	items := make([]*Building, 0, len(s.buildings))
	for _, b := range s.buildings {
		b.UnitCount = len(s.ListUnitsByBuilding(b.ID))
		items = append(items, b)
	}
	return items
}

func (s *Service) UpdateBuilding(b Building) (*Building, error) {
	existing, ok := s.buildings[b.ID]
	if !ok {
		return nil, ErrBuildingNotFound
	}
	if b.Name == "" || b.Code == "" || b.Address == "" {
		return nil, errors.New("building name, code, and address are required")
	}
	existing.Name, existing.Code, existing.Address = b.Name, b.Code, b.Address
	existing.Description, existing.Status, existing.UpdatedAt = b.Description, b.Status, time.Now()
	return existing, nil
}

func (s *Service) DeleteBuilding(id uint64) error {
	if _, ok := s.buildings[id]; !ok {
		return ErrBuildingNotFound
	}
	if len(s.ListUnitsByBuilding(id)) > 0 {
		return ErrBuildingHasRecords
	}
	for floorID, floor := range s.floors {
		if floor.BuildingID == id {
			delete(s.floors, floorID)
		}
	}
	delete(s.buildings, id)
	return nil
}

func (s *Service) DeleteInvoice(id uint64) error {
	if _, ok := s.invoices[id]; !ok {
		return ErrInvoiceNotFound
	}
	for _, payment := range s.payments {
		if payment.InvoiceID == id {
			return ErrInvoiceHasPayments
		}
	}
	delete(s.invoices, id)
	return nil
}

func (s *Service) DeletePayment(id uint64) error {
	payment, ok := s.payments[id]
	if !ok {
		return ErrPaymentNotFound
	}
	delete(s.payments, id)
	if invoice, ok := s.invoices[payment.InvoiceID]; ok {
		paid := 0.0
		for _, existing := range s.payments {
			if existing.InvoiceID == invoice.ID {
				paid += existing.Amount
			}
		}
		invoice.Status = invoiceStatusFor(paid, invoice.Amount)
	}
	return nil
}

func invoiceStatusFor(paid, total float64) string {
	switch {
	case paid <= 0:
		return "Pending"
	case paid >= total:
		return "Paid"
	default:
		return "Partially Paid"
	}
}

func (s *Service) GetBuilding(id uint64) (*Building, error) {
	building, ok := s.buildings[id]
	if !ok {
		return nil, ErrBuildingNotFound
	}
	return building, nil
}

func (s *Service) CreateFloor(f Floor) (*Floor, error) {
	if f.ID == 0 {
		f.ID = uint64(len(s.floors) + 1)
	}
	if f.BuildingID == 0 {
		return nil, errors.New("building id is required")
	}
	if f.Name == "" {
		return nil, errors.New("floor name is required")
	}

	s.floors[f.ID] = &f
	return s.floors[f.ID], nil
}

func (s *Service) ListFloorsByBuilding(buildingID uint64) []*Floor {
	items := make([]*Floor, 0)
	for _, f := range s.floors {
		if f.BuildingID == buildingID {
			items = append(items, f)
		}
	}
	return items
}

func (s *Service) CreateUnit(u Unit) (*Unit, error) {
	if u.ID == 0 {
		u.ID = uint64(len(s.units) + 1)
	}
	if u.BuildingID == 0 {
		return nil, errors.New("building id is required")
	}
	if u.Number == "" {
		return nil, errors.New("unit number is required")
	}
	if u.Type == "" {
		return nil, errors.New("unit type is required")
	}

	u.Status = "Vacant"
	s.units[u.ID] = &u
	return s.units[u.ID], nil
}

func (s *Service) ListUnitsByBuilding(buildingID uint64) []*Unit {
	items := make([]*Unit, 0)
	for _, unit := range s.units {
		if unit.BuildingID == buildingID {
			items = append(items, unit)
		}
	}
	return items
}

func (s *Service) GetUnit(id uint64) (*Unit, error) {
	unit, ok := s.units[id]
	if !ok {
		return nil, ErrUnitNotFound
	}
	return unit, nil
}

func (s *Service) UpdateUnit(unit Unit) (*Unit, error) {
	if unit.ID == 0 || unit.Number == "" || unit.Type == "" {
		return nil, errors.New("unit id, number, and type are required")
	}
	if _, ok := s.units[unit.ID]; !ok {
		return nil, ErrUnitNotFound
	}
	unit.Status = s.units[unit.ID].Status
	s.units[unit.ID] = &unit
	return &unit, nil
}

func (s *Service) DeleteUnit(id uint64) error {
	if _, ok := s.units[id]; !ok {
		return ErrUnitNotFound
	}
	delete(s.units, id)
	return nil
}

func (s *Service) CreateTenant(t Tenant) (*Tenant, error) {
	if t.ID == 0 {
		t.ID = uint64(len(s.tenants) + 1)
	}
	if t.Type == "" {
		return nil, errors.New("tenant type is required")
	}
	if t.FullName == "" && t.CompanyName == "" {
		return nil, errors.New("tenant name is required")
	}

	s.tenants[t.ID] = &t
	return s.tenants[t.ID], nil
}

func (s *Service) ListTenants(buildingID uint64) []*Tenant {
	items := make([]*Tenant, 0, len(s.tenants))
	for _, tenant := range s.tenants {
		if buildingID != 0 && tenant.BuildingID != buildingID {
			continue
		}
		items = append(items, tenant)
	}
	return items
}

func (s *Service) GetTenant(id uint64) (*Tenant, error) {
	tenant, ok := s.tenants[id]
	if !ok {
		return nil, ErrTenantNotFound
	}
	return tenant, nil
}

func (s *Service) UpdateTenant(tenant Tenant) (*Tenant, error) {
	if tenant.ID == 0 || tenant.Type == "" {
		return nil, errors.New("tenant id and type are required")
	}
	if tenant.FullName == "" && tenant.CompanyName == "" {
		return nil, errors.New("tenant name is required")
	}
	existing, ok := s.tenants[tenant.ID]
	if !ok {
		return nil, ErrTenantNotFound
	}
	tenant.BuildingID = existing.BuildingID
	tenant.CreatedAt = existing.CreatedAt
	tenant.UpdatedAt = time.Now()
	s.tenants[tenant.ID] = &tenant
	return &tenant, nil
}

func (s *Service) DeleteTenant(id uint64) error {
	if _, ok := s.tenants[id]; !ok {
		return ErrTenantNotFound
	}
	for _, contract := range s.contracts {
		if contract.TenantID == id {
			return ErrTenantHasContracts
		}
	}
	delete(s.tenants, id)
	return nil
}

func (s *Service) CreateContract(c Contract) (*Contract, error) {
	if c.ID == 0 {
		c.ID = uint64(len(s.contracts) + 1)
	}
	if c.UnitID == 0 {
		return nil, errors.New("unit id is required")
	}
	if c.TenantID == 0 {
		return nil, errors.New("tenant id is required")
	}
	if c.ContractType == "" {
		return nil, errors.New("contract type is required")
	}
	if c.Status == "" {
		c.Status = "Active"
	}
	if c.Status == "Active" || c.Status == "Draft" {
		for _, existing := range s.contracts {
			if existing.UnitID == c.UnitID && existing.TenantID == c.TenantID && (existing.Status == "Active" || existing.Status == "Draft") {
				return nil, ErrDuplicateContract
			}
		}
	}
	if c.Status == "Active" && s.hasActiveContract(c.UnitID, 0) {
		return nil, ErrUnitHasActiveContract
	}

	s.contracts[c.ID] = &c
	if unit, ok := s.units[c.UnitID]; ok && c.Status == "Active" {
		unit.Status = "Occupied"
	}
	return s.contracts[c.ID], nil
}

func (s *Service) hasActiveContract(unitID, exceptContractID uint64) bool {
	for _, contract := range s.contracts {
		if contract.UnitID == unitID && contract.ID != exceptContractID && contract.Status == "Active" {
			return true
		}
	}
	return false
}

func (s *Service) ListContracts(buildingID uint64) []*Contract {
	items := make([]*Contract, 0, len(s.contracts))
	for _, contract := range s.contracts {
		if buildingID != 0 {
			unit, ok := s.units[contract.UnitID]
			if !ok || unit.BuildingID != buildingID {
				continue
			}
		}
		items = append(items, contract)
	}
	return items
}

func (s *Service) GetContract(id uint64) (*Contract, error) {
	contract, ok := s.contracts[id]
	if !ok {
		return nil, ErrContractNotFound
	}
	return contract, nil
}

func (s *Service) UpdateContract(contract Contract) (*Contract, error) {
	existing, ok := s.contracts[contract.ID]
	if !ok {
		return nil, ErrContractNotFound
	}
	contract.BuildingID = existing.BuildingID
	contract.UnitID = existing.UnitID
	contract.TenantID = existing.TenantID
	contract.CreatedAt = existing.CreatedAt
	contract.UpdatedAt = time.Now()
	if contract.Status == "Active" && s.hasActiveContract(contract.UnitID, contract.ID) {
		return nil, ErrUnitHasActiveContract
	}
	s.contracts[contract.ID] = &contract
	if unit, ok := s.units[contract.UnitID]; ok && contract.Status == "Cancelled" {
		unit.Status = "Vacant"
	}
	return &contract, nil
}

func (s *Service) DeleteContract(id uint64) error {
	contract, ok := s.contracts[id]
	if !ok {
		return ErrContractNotFound
	}
	for _, invoice := range s.invoices {
		if invoice.ContractID == id {
			return ErrContractHasRecords
		}
	}
	for _, document := range s.documents {
		if document.ContractID == id {
			return ErrContractHasRecords
		}
	}
	if unit, ok := s.units[contract.UnitID]; ok {
		unit.Status = "Vacant"
	}
	delete(s.contracts, id)
	return nil
}

func (s *Service) CreateDocument(document Document) (*Document, error) {
	if document.ContractID == 0 || document.Name == "" || document.Path == "" {
		return nil, errors.New("contract id, document name, and path are required")
	}
	document.ID = uint64(len(s.documents) + 1)
	document.CreatedAt = time.Now()
	s.documents[document.ID] = &document
	return s.documents[document.ID], nil
}

func (s *Service) ListDocumentsByContract(contractID uint64) []*Document {
	items := make([]*Document, 0)
	for _, document := range s.documents {
		if document.ContractID == contractID {
			items = append(items, document)
		}
	}
	return items
}

func (s *Service) CreateInvoice(i Invoice) (*Invoice, error) {
	if i.ID == 0 {
		i.ID = uint64(len(s.invoices) + 1)
	}
	if i.ContractID == 0 {
		return nil, errors.New("contract id is required")
	}
	if i.TenantID == 0 {
		return nil, errors.New("tenant id is required")
	}
	if i.UnitID == 0 {
		return nil, errors.New("unit id is required")
	}
	if i.Number == "" {
		return nil, errors.New("invoice number is required")
	}

	s.invoices[i.ID] = &i
	return s.invoices[i.ID], nil
}

func (s *Service) ListInvoices(buildingID uint64) []*Invoice {
	items := make([]*Invoice, 0, len(s.invoices))
	for _, invoice := range s.invoices {
		if buildingID != 0 && invoice.BuildingID != buildingID {
			continue
		}
		items = append(items, invoice)
	}
	return items
}

func (s *Service) CreatePayment(payment Payment) (*Payment, error) {
	if payment.InvoiceID == 0 || payment.PaymentReference == "" || payment.Amount <= 0 || payment.PaymentMethod == "" {
		return nil, errors.New("invoice, payment reference, amount, and payment method are required")
	}
	invoice, ok := s.invoices[payment.InvoiceID]
	if !ok {
		return nil, ErrInvoiceNotFound
	}
	paid := 0.0
	for _, existing := range s.payments {
		if existing.InvoiceID == payment.InvoiceID {
			paid += existing.Amount
		}
	}
	if payment.Amount > invoice.Amount-paid {
		return nil, errors.New("payment exceeds the invoice balance")
	}
	payment.ID = uint64(len(s.payments) + 1)
	payment.TenantID = invoice.TenantID
	payment.BuildingID = invoice.BuildingID
	payment.UnitID = invoice.UnitID
	payment.CreatedAt = time.Now()
	s.payments[payment.ID] = &payment
	paid += payment.Amount
	invoice.Status = "Partially Paid"
	if paid >= invoice.Amount {
		invoice.Status = "Paid"
	}
	return s.payments[payment.ID], nil
}

func (s *Service) ListPayments(buildingID uint64) []*Payment {
	items := make([]*Payment, 0, len(s.payments))
	for _, payment := range s.payments {
		if buildingID != 0 && payment.BuildingID != buildingID {
			continue
		}
		items = append(items, payment)
	}
	return items
}

func (s *Service) DashboardSummary(buildingID uint64) DashboardSummary {
	summary := DashboardSummary{}
	if buildingID == 0 {
		summary.Buildings, summary.Floors, summary.Units = len(s.buildings), len(s.floors), len(s.units)
		summary.Tenants, summary.Contracts, summary.Invoices = len(s.tenants), len(s.contracts), len(s.invoices)
		return summary
	}
	if _, ok := s.buildings[buildingID]; ok {
		summary.Buildings = 1
	}
	for _, floor := range s.floors {
		if floor.BuildingID == buildingID {
			summary.Floors++
		}
	}
	for _, unit := range s.units {
		if unit.BuildingID == buildingID {
			summary.Units++
		}
	}
	for _, tenant := range s.tenants {
		if tenant.BuildingID == buildingID {
			summary.Tenants++
		}
	}
	for _, contract := range s.contracts {
		if unit, ok := s.units[contract.UnitID]; ok && unit.BuildingID == buildingID {
			summary.Contracts++
		}
	}
	for _, invoice := range s.invoices {
		if invoice.BuildingID == buildingID {
			summary.Invoices++
		}
	}
	return summary
}

func (s *Service) CreateExpenseCategory(category ExpenseCategory) (*ExpenseCategory, error) {
	if category.Name == "" {
		return nil, errors.New("expense category name is required")
	}
	category.ID = uint64(len(s.expenseCategories) + 1)
	category.CreatedAt = time.Now()
	s.expenseCategories[category.ID] = &category
	return s.expenseCategories[category.ID], nil
}

func (s *Service) ListExpenseCategories() []*ExpenseCategory {
	items := make([]*ExpenseCategory, 0, len(s.expenseCategories))
	for _, category := range s.expenseCategories {
		items = append(items, category)
	}
	return items
}

func (s *Service) CreateExpense(expense Expense) (*Expense, error) {
	if expense.BuildingID == 0 || expense.CategoryID == 0 || expense.Amount <= 0 || expense.ExpenseDate == "" {
		return nil, errors.New("building, category, amount, and date are required")
	}
	expense.ID = uint64(len(s.expenses) + 1)
	expense.CreatedAt = time.Now()
	s.expenses[expense.ID] = &expense
	return s.expenses[expense.ID], nil
}

func (s *Service) ListExpenses(buildingID uint64) []*Expense {
	items := make([]*Expense, 0, len(s.expenses))
	for _, expense := range s.expenses {
		if buildingID != 0 && expense.BuildingID != buildingID {
			continue
		}
		items = append(items, expense)
	}
	return items
}
