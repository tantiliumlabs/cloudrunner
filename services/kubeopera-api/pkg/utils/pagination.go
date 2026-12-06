package utils

type Pagination struct {
	Page       int
	PerPage    int
	Total      int
	TotalPages int
}

func NewPagination(page, perPage, total int) *Pagination {
	if page < 1 {
		page = 1
	}
	if perPage < 1 {
		perPage = 20
	}

	totalPages := (total + perPage - 1) / perPage

	return &Pagination{
		Page:       page,
		PerPage:    perPage,
		Total:      total,
		TotalPages: totalPages,
	}
}

func (p *Pagination) Offset() int {
	return (p.Page - 1) * p.PerPage
}

func (p *Pagination) Limit() int {
	return p.PerPage
}
