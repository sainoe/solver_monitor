package monitor

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
)

type Server struct {
	monitor *Monitor
}

func NewServer(monitor *Monitor) *Server {
	return &Server{
		monitor: monitor,
	}
}

func (s *Server) RunWithContext(ctx context.Context, addr string) error {
	gin.SetMode(gin.ReleaseMode)
	router := gin.New()
	router.Use(gin.Recovery())

	// Setup routes
	router.GET("/stats/orders_filled", s.getOrdersFilledStats)
	router.GET("/stats/orders_filled/fill_stats", s.getFillStats)
	router.GET("/stats/orders_filled/fills_in_range", s.getOrderDetailsByRange)
	router.GET("/stats/orders_filled.csv", s.getOrdersFilledCSV)
	router.GET("/stats/batch_settlement_fees.csv", s.getBatchSettlementFeesCSV)
	router.GET("/stats/fees", s.getFeesStats)
	router.GET("/balances/latest", s.getLatestBalances)
	// TODO: needs pagination so I'm temporarily removing this
	// router.GET("/balances/range", s.getBalancesInTimeRange)

	srv := &http.Server{
		Addr:    addr,
		Handler: router,
	}

	// Graceful server shutdown
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		if err := srv.Shutdown(shutdownCtx); err != nil {
			s.monitor.logger.Error().Err(err).Msg("server shutdown error")
		}
	}()

	// Start server
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		return err
	}

	return nil
}

func (s *Server) getLatestBalances(c *gin.Context) {
	network := c.Query("network")
	asInteger := c.Query("as_integer")

	balances, err := s.monitor.GetDbLatestBalances(network)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to get balances"})
		return
	}

	if asInteger == "" {
		for i := range balances {
			balanceDecimal, err := decimal.NewFromString(balances[i].Balance)
			if err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "unexpected error"})
				return
			}
			balances[i].Balance = balanceDecimal.Shift(-int32(balances[i].Exponent)).String()
		}
	}

	balancesResponse := BalancesByNetworkResponse{}
	for _, balance := range balances {
		if _, ok := balancesResponse[balance.Network]; !ok {
			balancesResponse[balance.Network] = []DbBalance{}
		}
		// rm extra data from response
		b := DbBalance{
			Balance:   balance.Balance,
			Token:     balance.Token,
			Timestamp: balance.Timestamp,
		}
		if asInteger != "" {
			b.Exponent = balance.Exponent // relevant for integer response - exponent data is needed to get the correct decimal value
		}
		balancesResponse[balance.Network] = append(balancesResponse[balance.Network], b)
	}

	c.JSON(http.StatusOK, gin.H{"balances": balancesResponse})
}

func (s *Server) getBalancesInTimeRange(c *gin.Context) {
	from := c.Query("from")
	to := c.Query("to")
	network := c.Query("network")

	if network == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "network is required"})
		return
	}

	var fromTime, toTime time.Time
	var err error

	if from != "" {
		fromTime, err = time.Parse("2006-01-02", from)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid from date format, expected YYYY-MM-DD"})
			return
		}
	}

	if to != "" {
		toTime, err = time.Parse("2006-01-02", to)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid to date format, expected YYYY-MM-DD"})
			return
		}
	}

	balances, err := s.monitor.GetDbBalancesInTimeRange(network, fromTime, toTime)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to get balances"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"balances": balances})
}

type OrdersFilledStatsResponse struct {
	TotalSolverRevenue string                 `json:"total_solver_revenue"`
	TotalOrderCount    string                 `json:"total_order_count"`
	NetworkStats       []NetworkStatsResponse `json:"networks"`
}

type NetworkStatsResponse struct {
	TotalSolverRevenue string `json:"total_solver_revenue"`
	OrderCount         string `json:"order_count"`
	Network            string `json:"network"`
}

func toOrdersFilledStatsResponse(stats *OrderStatsSummary) OrdersFilledStatsResponse {
	return OrdersFilledStatsResponse{
		TotalSolverRevenue: strconv.FormatInt(stats.TotalSolverRevenue, 10),
		TotalOrderCount:    strconv.FormatInt(stats.TotalOrderCount, 10),
		NetworkStats:       toNetworkStatsResponse(stats.NetworkOrderStats),
	}
}

func toNetworkStatsResponse(stats []NetworkOrderStats) []NetworkStatsResponse {
	networkStats := []NetworkStatsResponse{}
	for _, stat := range stats {
		chainName, ok := ChainIdToNetwork[stat.Network]
		if !ok {
			chainName = stat.Network
		}
		networkStats = append(networkStats, NetworkStatsResponse{
			TotalSolverRevenue: strconv.FormatInt(stat.TotalSolverRevenue, 10),
			OrderCount:         strconv.FormatInt(stat.OrderCount, 10),
			Network:            chainName,
		})
	}
	return networkStats
}

// if from and to are not provided, the stats are aggregated over all records
func (s *Server) getOrdersFilledStats(c *gin.Context) {
	asInteger := c.Query("as_integer")
	filler := c.Query("filler")
	if filler == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "filler address is required"})
		return
	}

	stats, err := s.monitor.GetDbFilledOrderStats(filler)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to get stats"})
		return
	}

	resp := toOrdersFilledStatsResponse(stats)
	if asInteger == "" {
		resp.TotalSolverRevenue = decimal.NewFromInt(stats.TotalSolverRevenue).Shift(-6).String()
		for i := range resp.NetworkStats {
			totalSolverRevenue, err := decimal.NewFromString(resp.NetworkStats[i].TotalSolverRevenue)
			if err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "unexpected error"})
				return
			}
			resp.NetworkStats[i].TotalSolverRevenue = totalSolverRevenue.Shift(-6).String()
		}
	}

	c.JSON(http.StatusOK, gin.H{"orders_filled": resp})
}

func (s *Server) getFeesStats(c *gin.Context) {
	asInteger := c.Query("as_integer")

	stats, err := s.monitor.GetDbFeesStats()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to get stats"})
		return
	}

	if asInteger == "" {
		ethTotalDecimal, err := decimal.NewFromString(stats.TotalGasETH)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "unexpected error"})
			s.monitor.logger.Error().Err(err).Msg("failed to convert total gas used to decimal [eth]")
			return
		}
		stats.TotalGasETH = ethTotalDecimal.Shift(-18).String()

		avaxTotalDecimal, err := decimal.NewFromString(stats.TotalGasAVAX)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "unexpected error"})
			s.monitor.logger.Error().Err(err).Msg("failed to convert total gas used to decimal [avax]")
			return
		}
		stats.TotalGasAVAX = avaxTotalDecimal.Shift(-18).String()

		for i := range stats.NetworkStats {
			if stats.NetworkStats[i].Network == AVALANCHE_NETWORK {
				networkTotalDecimal, err := decimal.NewFromString(stats.NetworkStats[i].TotalGasAVAX)
				if err != nil {
					c.JSON(http.StatusInternalServerError, gin.H{"error": "unexpected error"})
					return
				}
				stats.NetworkStats[i].TotalGasAVAX = networkTotalDecimal.Shift(-18).String()
				continue
			}

			networkTotalDecimal, err := decimal.NewFromString(stats.NetworkStats[i].TotalGasETH)
			if err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "unexpected error"})
				return
			}
			stats.NetworkStats[i].TotalGasETH = networkTotalDecimal.Shift(-18).String()
		}
	}

	// Parameters are optional, pass them to monitor as is
	c.JSON(http.StatusOK, gin.H{"fees": stats})
}

func (s *Server) getFillStats(c *gin.Context) {
	filler := c.Query("filler")
	if filler == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "filler address is required"})
		return
	}

	response, err := s.monitor.GetDbFillStats(filler)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to get stats"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"orders": response})
}

func (s *Server) getOrderDetailsByRange(c *gin.Context) {
	network := c.Query("network")
	startBlock := c.Query("start_block")
	filler := c.Query("filler")

	if network == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "network is required"})
		return
	}

	startFromBlock := uint64(0)
	if startBlock != "" {
		asInt, err := strconv.ParseUint(startBlock, 10, 64)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid start block"})
			return
		}
		startFromBlock = asInt
	}

	response, err := s.monitor.GetOrderDetailsByRange(network, startFromBlock, filler)
	if err != nil {
		s.monitor.logger.Error().Err(err).Msg("failed to get fill stats")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to get stats"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"orders": response})
}

func (s *Server) getBatchSettlementFeesCSV(c *gin.Context) {
	// Get month range parameter, default 6 months
	monthsRange := 6
	if mp := c.Query("months"); mp != "" {
		var err error
		monthsRange, err = strconv.Atoi(mp)
		if err != nil {
			s.monitor.logger.Error().Err(err).Msg("failed to parse months parameter")
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid months parameter"})
			return
		}
		if monthsRange < 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "months must be positive"})
			return
		}
	}

	// Calculate start date: first day of the month N months ago
	now := time.Now().UTC()
	minDate := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -monthsRange, 0)

	batchSettlementFees, err := s.monitor.GetDbBatchSettlementFees(minDate.Unix())
	if err != nil {
		s.monitor.logger.Error().Err(err).Msg("failed to get batch settlement fees")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to get batch settlement fees"})
		return
	}

	// Set headers for CSV download
	c.Header("Content-Type", "text/csv")
	c.Header("Content-Disposition", "attachment; filename=batch_settlement_fees.csv")

	// Write CSV header
	_, err = c.Writer.Write([]byte("timestamp, gas_used_wei, gas_used_usd, network, height, tx_hash\n"))
	if err != nil {
		s.monitor.logger.Error().Err(err).Msg("failed to write CSV header")
		return
	}

	// Write CSV rows
	for _, b := range batchSettlementFees {
		dateTs := time.Unix(b.Timestamp, 0)
		line := dateTs.Format(time.RFC3339) + "," +
			strconv.FormatInt(b.GasUsedWei, 10) + "," +
			strconv.FormatFloat(b.GasUsedUsd, 'f', -1, 64) + "," +
			strconv.Quote(b.Network) + "," +
			strconv.FormatInt(b.Height, 10) + "," +
			strconv.Quote(b.TxHash) + "\n"
		_, err = c.Writer.Write([]byte(line))
		if err != nil {
			s.monitor.logger.Error().Err(err).Msg("failed to write CSV row")
			return
		}
	}
}

func (s *Server) getOrdersFilledCSV(c *gin.Context) {
	filler := c.Query("filler")
	if filler == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "filler address is required"})
		return
	}

	// Get month range parameter, default 6 months
	monthsRange := 6
	if mp := c.Query("months"); mp != "" {
		var err error
		monthsRange, err = strconv.Atoi(mp)
		if err != nil {
			s.monitor.logger.Error().Err(err).Msg("failed to parse months parameter")
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid months parameter"})
			return
		}
		if monthsRange < 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "months must be positive"})
			return
		}
	}

	// Calculate start date: first day of the month N months ago
	now := time.Now().UTC()
	minDate := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -monthsRange, 0)

	orders, err := s.monitor.GetDbOrdersFilled(minDate, filler)
	if err != nil {
		s.monitor.logger.Error().Err(err).Msg("failed to get orders filled")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to get orders filled"})
		return
	}

	// Set headers for CSV download
	c.Header("Content-Type", "text/csv")
	c.Header("Content-Disposition", "attachment; filename=batch_settlement_fees.csv")

	// Write CSV header
	_, err = c.Writer.Write([]byte("ingestion_timestamp, amount_in, amount_out, solver_revenue, sender, network, height, tx_hash\n"))
	if err != nil {
		s.monitor.logger.Error().Err(err).Msg("failed to write CSV header")
		return
	}

	// Write CSV rows
	for _, o := range orders {

		senderAddr := common.HexToAddress(o.Sender)

		line := o.IngestionTimestamp.Format(time.RFC3339) + "," +
			o.AmountIn + "," +
			o.AmountOut + "," +
			strconv.FormatInt(o.SolverRevenue, 10) + "," +
			senderAddr.String() + "," +
			o.SourceDomain + "," +
			strconv.FormatInt(o.Height, 10) + "," +
			strconv.Quote(o.TxHash) + "\n"
		_, err = c.Writer.Write([]byte(line))
		if err != nil {
			s.monitor.logger.Error().Err(err).Msg("failed to write CSV row")
			return
		}
	}
}
